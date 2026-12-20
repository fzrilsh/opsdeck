package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"opsdeck/internal/agenthub"
	"opsdeck/internal/config"
	"opsdeck/internal/devices"
	"opsdeck/internal/domain"
	"opsdeck/internal/push"
)

func TestStoreAndHybridMemorySearch(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	sess, err := store.CreateSession("Test Chat", "chat", "fast")
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	if _, err := store.AddMessage(Message{SessionID: sess.ID, Role: "user", Content: "cek neolite"}); err != nil {
		t.Fatalf("AddMessage failed: %v", err)
	}
	msgs, err := store.ListMessages(sess.ID, 10)
	if err != nil || len(msgs) != 1 || msgs[0].Content != "cek neolite" {
		t.Fatalf("unexpected messages: %+v err=%v", msgs, err)
	}

	// Fake Google embed server returning orthogonal vectors so RRF fusion is deterministic.
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		text := ""
		if len(req.Content.Parts) > 0 {
			text = strings.ToLower(req.Content.Parts[0].Text)
		}
		vec := []float32{0.0, 1.0, 0.0}
		if strings.Contains(text, "deploy") || strings.Contains(text, "ship") {
			vec = []float32{1.0, 0.0, 0.0}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"embedding": map[string]any{"values": vec},
		})
	}))
	defer embedSrv.Close()

	_, _ = store.CreateProviderKey(ProviderGoogle, "TestEmbedKey", "AIzaFakeTestKey123456", 0)
	pool := NewProviderPool(store)
	pool.googleBaseURL = embedSrv.URL
	mem := NewMemoryManager(store, pool)

	ctx := context.Background()
	r1, err := mem.Save(ctx, "runbook", "Deploy OpsDeck", "Use make deploy on MacBook to cross-compile and rsync to neolite.", "test")
	if err != nil {
		t.Fatalf("Save r1 failed: %v", err)
	}
	if !r1.HasVector {
		t.Fatalf("expected vector to be stored for r1")
	}
	_, err = mem.Save(ctx, "note", "PR Bot", "PR automation runs inside tmux on neolite.", "test")
	if err != nil {
		t.Fatalf("Save r2 failed: %v", err)
	}

	// Ensure noisy punctuation does not break FTS5 AND vector matches semantically even for "ship".
	hits, err := mem.Search(ctx, "how to ship? (opsdeck/vps)!", 3)
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(hits) == 0 || hits[0].ID != r1.ID {
		t.Fatalf("expected deploy runbook first via RRF hybrid search, got: %+v", hits)
	}
}

func TestProviderPoolFailover429(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	// Mask check
	if got := MaskKey("AIzaSyABCDEF1234567890"); got != "AIzaSy...7890" {
		t.Fatalf("unexpected MaskKey: %q", got)
	}

	var googleHits atomic.Int32
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		googleHits.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer googleSrv.Close()

	groqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gsk_test_ok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Groq \"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"fallback ok\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer groqSrv.Close()

	_, _ = store.CreateProviderKey(ProviderGoogle, "G1", "AIzaFake1111111111", 0)
	_, _ = store.CreateProviderKey(ProviderGoogle, "G2", "AIzaFake2222222222", 1)
	_, _ = store.CreateProviderKey(ProviderGroq, "Q1", "gsk_test_ok", 0)

	pool := NewProviderPool(store)
	pool.googleBaseURL = googleSrv.URL
	pool.groqBaseURL = groqSrv.URL

	// Pool stops on Groq (3rd entry in T2_DEFAULT). Verify both Google keys rotated then fell back to Groq!
	var streamed strings.Builder
	res, err := pool.StreamChat(
		context.Background(),
		TierT2Default,
		"You are helpful.",
		[]ChatMessage{{Role: "user", Content: "ping"}},
		nil,
		func(delta string) { streamed.WriteString(delta) },
	)
	if err != nil {
		t.Fatalf("StreamChat failover failed: %v", err)
	}
	if streamed.String() != "Groq fallback ok" || res.Provider != ProviderGroq {
		t.Fatalf("unexpected failover result: text=%q res=%+v", streamed.String(), res)
	}
	if googleHits.Load() < 2 {
		t.Fatalf("expected Google keys to be attempted before Groq fallback, got %d hits", googleHits.Load())
	}
}

func TestSafetyGateApprovalRejectionAndTruncation(t *testing.T) {
	reg := NewToolRegistry()
	var ran atomic.Int32
	var sawSkip atomic.Bool

	reg.RegisterBuiltin(ToolSpec{
		Name:                 "mock_dangerous",
		Description:          "Runs mock command",
		RequiresConfirmation: true,
	}, func(_ context.Context, _ string, raw json.RawMessage) (string, error) {
		ran.Add(1)
		var p struct {
			Skip bool `json:"dangerously_skip_permissions"`
		}
		_ = json.Unmarshal(raw, &p)
		sawSkip.Store(p.Skip)
		return strings.Repeat("x", MaxToolOutputChars+500), nil
	})

	// 1. Rejection must prevent execution
	out, status, _, _, err := reg.Execute(context.Background(), "sess_1", "mock_dangerous", json.RawMessage(`{"cmd":"rm"}`), func(req ConfirmationRequest) {
		go func() {
			_ = reg.ResolveConfirmation(req.ApprovalID, false, nil)
		}()
	})
	if err != nil || status != "rejected" || ran.Load() != 0 {
		t.Fatalf("expected clean rejection without execution: out=%q status=%q ran=%d err=%v", out, status, ran.Load(), err)
	}

	// 2. Approval with overrideArgs merges cleanly and caps long output
	out, status, _, _, err = reg.Execute(context.Background(), "sess_1", "mock_dangerous", json.RawMessage(`{"cmd":"echo hi"}`), func(req ConfirmationRequest) {
		go func() {
			_ = reg.ResolveConfirmation(req.ApprovalID, true, json.RawMessage(`{"dangerously_skip_permissions":true}`))
		}()
	})
	if err != nil || status != "done" || ran.Load() != 1 || !sawSkip.Load() {
		t.Fatalf("expected approved execution with override: status=%q ran=%d sawSkip=%v err=%v", status, ran.Load(), sawSkip.Load(), err)
	}
	if len(out) > MaxToolOutputChars+64 || !strings.Contains(out, "[truncated") {
		t.Fatalf("expected truncated output around %d chars, got len=%d", MaxToolOutputChars, len(out))
	}
}

func TestAsyncJobFollowupMessage(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	sess, err := store.CreateSession("ITAT Fix", "chat", "fast")
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	hub := agenthub.NewHub("secret")
	pushMgr := push.NewManager(dataDir, "test@example.com")
	pool := NewProviderPool(store)
	mem := NewMemoryManager(store, pool)
	reg := NewToolRegistry()
	orch := NewOrchestrator(store, pool, mem, reg, hub, pushMgr)

	ch, unsub := orch.Subscribe(sess.ID)
	defer unsub()

	orch.HandleAsyncJobEvent(agenthub.JobEvent{
		JobID:          "job_123",
		SessionID:      sess.ID,
		DeviceID:       "macbook",
		Status:         "completed",
		Title:          "ITAT Project",
		ConversationID: "ef811583-c15a-4de2-9161-f9181a53c959",
		Summary:        "Fixed auth middleware tests and all checks passed.",
	})

	var sawJobUpdate, sawMsgAppended bool
	timeout := time.After(2 * time.Second)
	for !(sawJobUpdate && sawMsgAppended) {
		select {
		case ev := <-ch:
			if ev.Type == "job_update" {
				sawJobUpdate = true
			} else if ev.Type == "message_appended" {
				sawMsgAppended = true
			}
		case <-timeout:
			t.Fatalf("timed out waiting for SSE events (job=%v msg=%v)", sawJobUpdate, sawMsgAppended)
		}
	}

	msgs, err := store.ListMessages(sess.ID, 10)
	if err != nil || len(msgs) != 1 || !strings.Contains(msgs[0].Content, "Fixed auth middleware tests") {
		t.Fatalf("expected follow-up assistant message persisted, got: %+v err=%v", msgs, err)
	}
	jobs, err := store.ListAsyncJobs(sess.ID, 10)
	if err != nil || len(jobs) != 1 || jobs[0].Status != "completed" {
		t.Fatalf("expected async job persisted, got: %+v err=%v", jobs, err)
	}
}

func TestAgentAvailableWhenMacBookOffline(t *testing.T) {
	dataDir := t.TempDir()
	hub := agenthub.NewHub("secret")
	devStore := devices.NewStore(nil)
	_ = devStore.EnsureSeedDevices(context.Background(), "neolite", "neolite")

	handler, err := NewSystem(BuiltinDeps{
		Config:  config.ServerConfig{DataDir: dataDir, HubDeviceID: "neolite", HubDeviceLabel: "neolite"},
		Hub:     hub,
		Devices: devStore,
	}, nil)
	if err != nil {
		t.Fatalf("NewSystem failed: %v", err)
	}
	defer func() { _ = handler.Close() }()

	mux := http.NewServeMux()
	handler.RegisterRoutes(mux, func(fn http.HandlerFunc) http.Handler {
		return fn
	})

	statusReq := httptest.NewRequest(http.MethodGet, "/api/agent/status", nil)
	statusRec := httptest.NewRecorder()
	mux.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/agent/status, got %d: %s", statusRec.Code, statusRec.Body.String())
	}
	var st map[string]any
	if err := json.Unmarshal(statusRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("invalid status JSON: %v", err)
	}
	if macConn, _ := st["macConnected"].(bool); macConn {
		t.Fatalf("expected macConnected=false, got true")
	}
	onlineDevs, ok := st["onlineDevices"].([]any)
	if !ok || len(onlineDevs) == 0 {
		t.Fatalf("expected at least local hub in onlineDevices, got %+v", st["onlineDevices"])
	}
	if tc, _ := st["toolsCount"].(float64); tc <= 0 {
		t.Fatalf("expected positive toolsCount, got %v", st["toolsCount"])
	}

	// Operational endpoints must remain accessible even while MacBook agent is offline.
	checks := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/agent/sessions", ""},
		{http.MethodPost, "/api/agent/sessions", `{"title":"x"}`},
		{http.MethodGet, "/api/agent/keys", ""},
		{http.MethodGet, "/api/agent/settings", ""},
		{http.MethodGet, "/api/agent/tools", ""},
	}
	for _, c := range checks {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
			t.Fatalf("%s %s: expected 200/201 when MacBook offline, got %d (%s)", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
}

func TestMultiDeviceToolResolutionAndActiveDevice(t *testing.T) {
	ctx := context.Background()
	hub := agenthub.NewHub("secret")
	devStore := devices.NewStore(nil)
	_ = devStore.EnsureSeedDevices(ctx, "neolite", "neolite")
	_, err := devStore.CreateDevice(ctx, devices.CreateDeviceInput{
		ID:           "pc-rumah",
		Name:         "Home Windows PC",
		Kind:         devices.KindWorkstation,
		OS:           "windows",
		Arch:         "amd64",
		Capabilities: []string{"telemetry", "shell", "terminal"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := devStore.CreateDevice(ctx, devices.CreateDeviceInput{
		ID:        "macbook",
		Name:      "MacBook Pro",
		Kind:      devices.KindWorkstation,
		OS:        "darwin",
		Transport: devices.TransportWS,
	}); err != nil {
		t.Fatal(err)
	}
	hub.SetDeviceStore(devStore)

	// Connect pc-rumah via WS using an exchanged per-device token.
	en, err := devStore.CreateEnrollmentToken(ctx, "pc-rumah", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ex, err := devStore.ExchangeEnrollmentToken(ctx, en.Token)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(hub.HandleWS))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?deviceId=pc-rumah"
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+ex.Token)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_ = conn.WriteJSON(map[string]any{
		"type":         "register_tools",
		"deviceId":     "pc-rumah",
		"label":        "Home Windows PC",
		"os":           "windows",
		"arch":         "amd64",
		"kind":         "workstation",
		"capabilities": []string{"telemetry", "shell", "terminal"},
		"tools": []map[string]any{
			{"name": "run_shell", "description": "run shell", "requiresConfirmation": true, "parametersSchema": json.RawMessage(`{"type":"object"}`)},
		},
	})
	go func() {
		for {
			_, raw, rerr := conn.ReadMessage()
			if rerr != nil {
				return
			}
			var call struct {
				Type     string `json:"type"`
				ReqID    string `json:"reqId"`
				ToolName string `json:"toolName"`
			}
			if json.Unmarshal(raw, &call) == nil && call.Type == "tool_call" {
				_ = conn.WriteJSON(map[string]any{
					"type":    "tool_result",
					"reqId":   call.ReqID,
					"ok":      true,
					"content": "win-shell-ok",
				})
			}
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !hub.DeviceStatus("pc-rumah").Connected && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !hub.DeviceStatus("pc-rumah").Connected {
		t.Fatal("pc-rumah failed to connect")
	}

	reg := NewToolRegistry()
	deps := BuiltinDeps{
		Config:  config.ServerConfig{HubDeviceID: "neolite", HubDeviceLabel: "neolite"},
		Hub:     hub,
		Devices: devStore,
	}
	RegisterBuiltinTools(reg, deps)

	// 1. Multiple shell-capable devices and no device_id/activeDeviceId -> prompt with availableDevices.
	out, status, _, _, err := reg.Execute(ctx, "s1", "run_shell", json.RawMessage(`{"command":"hostname"}`), func(req ConfirmationRequest) {
		go func() { _ = reg.ResolveConfirmation(req.ApprovalID, true, nil) }()
	})
	if err != nil || status != "done" || !strings.Contains(out, "availableDevices") || !strings.Contains(out, "pc-rumah") {
		t.Fatalf("expected availableDevices prompt, got status=%q err=%v out=%s", status, err, out)
	}

	// 2. activeDeviceId in context routes directly to pc-rumah.
	activeCtx := withActiveDeviceID(ctx, "pc-rumah")
	out2, status2, _, _, err2 := reg.Execute(activeCtx, "s1", "run_shell", json.RawMessage(`{"command":"hostname"}`), func(req ConfirmationRequest) {
		go func() { _ = reg.ResolveConfirmation(req.ApprovalID, true, nil) }()
	})
	if err2 != nil || status2 != "done" || out2 != "win-shell-ok" {
		t.Fatalf("expected activeDeviceId routing to pc-rumah, got status=%q err=%v out=%s", status2, err2, out2)
	}

	// 3. Explicit friendly name for offline macbook returns clear offline error.
	_, status3, _, _, err3 := reg.Execute(ctx, "s1", "run_shell", json.RawMessage(`{"device_id":"MacBook Pro","command":"hostname"}`), func(req ConfirmationRequest) {
		go func() { _ = reg.ResolveConfirmation(req.ApprovalID, true, nil) }()
	})
	if err3 == nil || status3 != "error" || !strings.Contains(err3.Error(), "currently offline") {
		t.Fatalf("expected clear offline error for macbook, got status=%q err=%v", status3, err3)
	}

	// 4. Sole online capable device is auto-selected when other capable devices are offline.
	if _, err := devStore.CreateDevice(ctx, devices.CreateDeviceInput{
		ID:           "win-off",
		Name:         "Offline Windows",
		Kind:         devices.KindWorkstation,
		OS:           "windows",
		Transport:    devices.TransportWS,
		Capabilities: []string{"desktopControl"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := devStore.TouchLastSeen(ctx, "pc-rumah", "windows", "amd64", []string{"telemetry", "shell", "terminal", "desktopControl"}); err != nil {
		t.Fatal(err)
	}
	dev, prompt, rerr := resolveTargetDevice(ctx, deps, "", "desktopControl")
	if rerr != nil || prompt != "" || dev == nil || dev.ID != "pc-rumah" {
		t.Fatalf("expected sole online desktopControl device pc-rumah auto-selected, got dev=%+v prompt=%q err=%v", dev, prompt, rerr)
	}
}

func TestMediaStoreExtractAndServe(t *testing.T) {
	dataDir := t.TempDir()
	hub := agenthub.NewHub("secret")
	handler, err := NewSystem(BuiltinDeps{
		Config: config.ServerConfig{DataDir: dataDir},
		Hub:    hub,
	}, nil)
	if err != nil {
		t.Fatalf("NewSystem failed: %v", err)
	}
	defer func() { _ = handler.Close() }()

	fakeJpeg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0xFF, 0xD9}
	b64 := base64.StdEncoding.EncodeToString(fakeJpeg)

	handler.registry.RegisterBuiltin(ToolSpec{
		Name:        "mock_screenshot",
		Description: "Returns fake screenshot media payload",
	}, func(_ context.Context, _ string, _ json.RawMessage) (string, error) {
		raw, _ := json.Marshal(map[string]any{
			"summary": "Captured MacBook display.",
			"__opsdeck_media__": map[string]any{
				"mimeType":   "image/jpeg",
				"filename":   "shot.jpg",
				"width":      1280,
				"height":     800,
				"caption":    "Safari OpsDeck",
				"dataBase64": b64,
			},
		})
		return string(raw), nil
	})

	cleaned, status, _, att, err := handler.registry.Execute(context.Background(), "sess_1", "mock_screenshot", nil, nil)
	if err != nil || status != "done" || att == nil {
		t.Fatalf("expected saved attachment: status=%q att=%+v err=%v", status, att, err)
	}
	if strings.Contains(cleaned, b64) || !strings.Contains(cleaned, att.URL) {
		t.Fatalf("expected base64 stripped and URL referenced, got: %q", cleaned)
	}

	// Persist and reload attachment metadata through Store
	sess, err := handler.store.CreateSession("Screenshot Chat", "chat", "fast")
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	if _, err := handler.store.AddMessage(Message{
		SessionID:   sess.ID,
		Role:        "assistant",
		Content:     "Berikut hasil screenshot.",
		Attachments: []MediaAttachment{*att},
	}); err != nil {
		t.Fatalf("AddMessage failed: %v", err)
	}
	msgs, err := handler.store.ListMessages(sess.ID, 10)
	if err != nil || len(msgs) != 1 || len(msgs[0].Attachments) != 1 || msgs[0].Attachments[0].ID != att.ID {
		t.Fatalf("expected persisted attachment on ListMessages, got: %+v err=%v", msgs, err)
	}

	// Serve via HTTP (must work even when MacBook is offline, and block traversal)
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux, func(fn http.HandlerFunc) http.Handler { return fn })

	req := httptest.NewRequest(http.MethodGet, "/api/agent/media/"+att.ID, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" || len(rec.Body.Bytes()) != len(fakeJpeg) {
		t.Fatalf("unexpected media response: code=%d ct=%q len=%d", rec.Code, rec.Header().Get("Content-Type"), len(rec.Body.Bytes()))
	}

	badReq := httptest.NewRequest(http.MethodGet, "/api/agent/media/..%2F..%2Fetc%2Fpasswd", nil)
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, badReq)
	if badRec.Code == http.StatusOK {
		t.Fatalf("expected traversal request rejected, got 200")
	}
}

func TestDeprecatedGroqModelMigration(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := store.SetSetting("agent_config", `{"pools":{"T2_DEFAULT":[{"provider":"groq","model":"llama-3.1-8b-instant"}]}}`); err != nil {
		t.Fatalf("SetSetting failed: %v", err)
	}
	cfg := LoadConfigSnapshot(store)
	got := cfg.Pools[TierT2Default]
	if len(got) != 1 || got[0].Model != "openai/gpt-oss-20b" {
		t.Fatalf("expected llama-3.1-8b-instant migrated to openai/gpt-oss-20b, got %+v", got)
	}
}

func TestCompactDockerSummaryIncludesStopped(t *testing.T) {
	containers := make([]domain.DockerContainerInfo, 0, 16)
	for i := 0; i < 12; i++ {
		cpu := 1.2
		var mem uint64 = 32 * 1024 * 1024
		containers = append(containers, domain.DockerContainerInfo{
			Name:          fmt.Sprintf("infra-service-%d", i),
			Project:       "infra",
			State:         "running",
			Status:        "Up 3 days",
			CPUPercent:    &cpu,
			MemUsageBytes: &mem,
			Ports: []domain.PortBindingInfo{
				{HostIP: "0.0.0.0", HostPort: 8000 + i, ContainerPort: 80, Protocol: "tcp"},
			},
		})
	}
	containers = append(containers, domain.DockerContainerInfo{
		Name:    "infra-pkt-mail-relay-1",
		Project: "infra",
		Service: "pkt-mail-relay",
		State:   "exited",
		Status:  "Exited (0) 2 hours ago",
	})

	inv := &domain.DockerInventory{
		Target:       "neolite",
		Reachable:    true,
		Containers:   containers,
		RunningCount: 12,
		TotalCount:   13,
	}

	allRaw := mustCompactJSON(map[string]any{"neolite": compactDockerSummary(inv, "", "all")})
	if len(allRaw) >= MaxToolOutputChars {
		t.Fatalf("expected compact JSON for 13 containers < %d chars, got %d", MaxToolOutputChars, len(allRaw))
	}
	if !strings.Contains(allRaw, "infra-pkt-mail-relay-1") || !strings.Contains(allRaw, `"stoppedCount":1`) {
		t.Fatalf("expected exited infra-pkt-mail-relay-1 included, got: %s", allRaw)
	}

	filtered := compactDockerSummary(inv, "pkt", "stopped")
	if filtered.MatchedCount != 1 || filtered.Containers[0].Name != "infra-pkt-mail-relay-1" {
		t.Fatalf("expected stopped query 'pkt' to match infra-pkt-mail-relay-1, got: %+v", filtered)
	}
}

func TestDeprecatedGoogleModelMigrationAndDedup(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := store.SetSetting("agent_config", `{"pools":{"T2_DEFAULT":[{"provider":"google","model":"gemini-2.5-flash-lite"},{"provider":"groq","model":"openai/gpt-oss-20b"},{"provider":"google","model":"gemini-2.5-flash"}]}}`); err != nil {
		t.Fatalf("SetSetting failed: %v", err)
	}
	cfg := LoadConfigSnapshot(store)
	got := cfg.Pools[TierT2Default]
	if len(got) != 2 {
		t.Fatalf("expected 2 deduplicated models after migration, got %+v", got)
	}
	if got[0].Provider != ProviderGoogle || got[0].Model != "gemini-3.5-flash-lite" {
		t.Fatalf("expected migrated first model google/gemini-3.5-flash-lite, got %+v", got[0])
	}
	if got[1].Provider != ProviderGroq || got[1].Model != "openai/gpt-oss-20b" {
		t.Fatalf("expected second model groq/openai/gpt-oss-20b, got %+v", got[1])
	}
}

func TestToProviderMessagesStripsToolHistory(t *testing.T) {
	longText := strings.Repeat("a", 1500)
	history := []Message{
		{Role: "user", Content: "check containers"},
		{Role: "assistant", Content: "", ToolCalls: []ToolCallRecord{{ID: "c1", Name: "list_containers"}}},
		{Role: "tool", Content: `{"huge":"json payload"}`, ToolCallID: "c1", ModelUsed: "list_containers"},
		{Role: "assistant", Content: "All containers are healthy.", ToolCalls: []ToolCallRecord{{ID: "c2", Name: "ping"}}},
		{Role: "user", Content: longText},
	}

	out := toProviderMessages(history)
	if len(out) != 3 {
		t.Fatalf("expected 3 messages after stripping tool rows and empty assistant calls, got %d: %+v", len(out), out)
	}
	if out[0].Role != "user" || out[0].Content != "check containers" {
		t.Fatalf("unexpected msg[0]: %+v", out[0])
	}
	if out[1].Role != "assistant" || out[1].Content != "All containers are healthy." || len(out[1].ToolCalls) != 0 {
		t.Fatalf("expected stripped assistant msg[1], got %+v", out[1])
	}
	if len(out[2].Content) >= len(longText) || !strings.Contains(out[2].Content, "truncated") {
		t.Fatalf("expected msg[2] content truncated below %d chars, got len=%d", len(longText), len(out[2].Content))
	}
}

func TestParseRetryAfterCooldown(t *testing.T) {
	cases := []struct {
		msg  string
		want time.Duration
	}{
		{`Please try again in 16.23s. Need more tokens?`, 17 * time.Second},
		{`try again in 3.1s`, 10 * time.Second},
		{`try again in 95s`, 60 * time.Second},
		{`generic rate limit error`, 60 * time.Second},
	}
	for _, tc := range cases {
		if got := parseRetryAfterCooldown(tc.msg); got != tc.want {
			t.Fatalf("parseRetryAfterCooldown(%q) = %v, want %v", tc.msg, got, tc.want)
		}
	}
}

func makeTestPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 94, G: 106, B: 210, A: 255})
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func TestMediaStoreUploadAndReadSecurity(t *testing.T) {
	dataDir := t.TempDir()
	hub := agenthub.NewHub("secret")
	handler, err := NewSystem(BuiltinDeps{
		Config: config.ServerConfig{DataDir: dataDir},
		Hub:    hub,
	}, nil)
	if err != nil {
		t.Fatalf("NewSystem failed: %v", err)
	}
	defer func() { _ = handler.Close() }()

	mux := http.NewServeMux()
	handler.RegisterRoutes(mux, func(fn http.HandlerFunc) http.Handler { return fn })

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	p1, _ := mw.CreateFormFile("files", "../evil/chart.png")
	_, _ = p1.Write(makeTestPNG(12, 8))

	p2, _ := mw.CreateFormFile("files", "notes.txt")
	_, _ = p2.Write([]byte("hello opsdeck attachment"))

	p3, _ := mw.CreateFormFile("files", "poc.html")
	_, _ = p3.Write([]byte("<script>alert(1)</script>"))
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/agent/uploads", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	handler.handleUploadFiles(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", rec.Code, rec.Body.String())
	}

	var uploadRes struct {
		Attachments []MediaAttachment `json:"attachments"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &uploadRes); err != nil || len(uploadRes.Attachments) != 3 {
		t.Fatalf("unexpected upload response: %s (err=%v)", rec.Body.String(), err)
	}

	pngAtt := uploadRes.Attachments[0]
	if pngAtt.Kind != "image" || pngAtt.Filename != "chart.png" || pngAtt.Width != 12 || pngAtt.Height != 8 {
		t.Fatalf("unexpected PNG metadata: %+v", pngAtt)
	}
	txtAtt := uploadRes.Attachments[1]
	if txtAtt.Kind != "text" || txtAtt.Filename != "notes.txt" {
		t.Fatalf("unexpected TXT metadata: %+v", txtAtt)
	}
	htmlAtt := uploadRes.Attachments[2]
	if htmlAtt.Kind != "text" || !strings.HasPrefix(htmlAtt.MimeType, "text/html") {
		t.Fatalf("unexpected HTML metadata: %+v", htmlAtt)
	}

	// PNG must serve inline cleanly without CSP sandbox.
	getPNG := httptest.NewRecorder()
	mux.ServeHTTP(getPNG, httptest.NewRequest(http.MethodGet, pngAtt.URL, nil))
	if getPNG.Code != http.StatusOK || !strings.HasPrefix(getPNG.Header().Get("Content-Disposition"), "inline") {
		t.Fatalf("expected inline disposition for PNG, got code=%d disp=%q", getPNG.Code, getPNG.Header().Get("Content-Disposition"))
	}

	// HTML must force Content-Disposition: attachment + CSP sandbox.
	getHTML := httptest.NewRecorder()
	mux.ServeHTTP(getHTML, httptest.NewRequest(http.MethodGet, htmlAtt.URL, nil))
	if getHTML.Code != http.StatusOK ||
		!strings.HasPrefix(getHTML.Header().Get("Content-Disposition"), "attachment") ||
		getHTML.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("expected sandboxed attachment for HTML, got code=%d disp=%q csp=%q", getHTML.Code, getHTML.Header().Get("Content-Disposition"), getHTML.Header().Get("Content-Security-Policy"))
	}

	// Reject > 4 files in one upload request.
	var tooMany bytes.Buffer
	mw2 := multipart.NewWriter(&tooMany)
	for i := 0; i < 5; i++ {
		pw, _ := mw2.CreateFormFile("files", fmt.Sprintf("f%d.txt", i))
		_, _ = pw.Write([]byte("ok"))
	}
	_ = mw2.Close()
	reqTooMany := httptest.NewRequest(http.MethodPost, "/api/agent/uploads", &tooMany)
	reqTooMany.Header.Set("Content-Type", mw2.FormDataContentType())
	recTooMany := httptest.NewRecorder()
	handler.handleUploadFiles(recTooMany, reqTooMany)
	if recTooMany.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when uploading 5 files, got %d (%s)", recTooMany.Code, recTooMany.Body.String())
	}
}

func TestProviderMultimodalGoogleAndGroqFallback(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	var capturedGoogleBody string
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capturedGoogleBody = string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"gemini-ok\"}]}}]}\n\n")
	}))
	defer googleSrv.Close()

	var capturedGroqBody string
	groqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capturedGroqBody = string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"groq-ok\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer groqSrv.Close()

	pool := NewProviderPool(store)
	pool.googleBaseURL = googleSrv.URL
	pool.groqBaseURL = groqSrv.URL

	pngBytes := makeTestPNG(4, 4)
	msgs := []ChatMessage{
		{
			Role:    "user",
			Content: "inspect these",
			Attachments: []PromptAttachment{
				{ID: "att_img", Filename: "shot.png", MimeType: "image/png", Kind: "image", SizeBytes: int64(len(pngBytes)), Data: pngBytes},
				{ID: "att_pdf", Filename: "spec.pdf", MimeType: "application/pdf", Kind: "pdf", SizeBytes: 12, Data: []byte("%PDF-1.4\n")},
				{ID: "att_txt", Filename: "main.go", MimeType: "text/plain", Kind: "text", SizeBytes: 18, Data: []byte("package main\nfunc main(){}")},
			},
		},
	}

	gRes, err := pool.streamGoogle(context.Background(), "k", "gemini-3.5-flash-lite", "sys", msgs, nil, nil)
	if err != nil || gRes.Content != "gemini-ok" {
		t.Fatalf("streamGoogle failed: res=%+v err=%v", gRes, err)
	}
	if !strings.Contains(capturedGoogleBody, `"inline_data"`) ||
		!strings.Contains(capturedGoogleBody, `"image/png"`) ||
		!strings.Contains(capturedGoogleBody, `"application/pdf"`) ||
		!strings.Contains(capturedGoogleBody, "package main") ||
		!strings.Contains(capturedGoogleBody, "att_img") {
		t.Fatalf("expected inline_data and text parts in Google request, got: %s", capturedGoogleBody)
	}

	qRes, err := pool.streamGroq(context.Background(), "k", "openai/gpt-oss-20b", "sys", msgs, nil, nil)
	if err != nil || qRes.Content != "groq-ok" {
		t.Fatalf("streamGroq failed: res=%+v err=%v", qRes, err)
	}
	if strings.Contains(capturedGroqBody, `"image_url"`) ||
		!strings.Contains(capturedGroqBody, "package main") ||
		!strings.Contains(capturedGroqBody, `shot.png`) ||
		!strings.Contains(capturedGroqBody, "att_img") {
		t.Fatalf("expected UTF-8 text injection and safe binary fallback in Groq request, got: %s", capturedGroqBody)
	}
}

func TestCompactPrBotSummaryPreservesLiveBalanceUnderLimit(t *testing.T) {
	days := make([]map[string]any, 0, 30)
	for i := 0; i < 30; i++ {
		days = append(days, map[string]any{
			"day":    fmt.Sprintf("2026-11-%02d", (i%28)+1),
			"earned": 2.15,
			"tasks":  950,
		})
	}
	logs := make([]domain.PrLogEntry, 0, 30)
	for i := 0; i < 30; i++ {
		logs = append(logs, domain.PrLogEntry{
			ID:      fmt.Sprintf("log_%d", i),
			Level:   "INFO",
			Account: "akun2",
			Message: strings.Repeat("Verbose upstream log line padding ", 6),
		})
	}

	statusRaw, _ := json.Marshal(map[string]any{
		"bot": map[string]any{
			"running":     true,
			"restarts":    5,
			"accountMode": "inone",
			"accounts": []map[string]any{
				{"id": "akun2", "name": "aaz", "running": true, "loggedOut": false},
			},
		},
		"surfing": map[string]any{
			"enabled":       true,
			"running":       true,
			"sessionVisits": 1248,
			"sessionEarned": 0.595,
		},
		"settingsSummary": map[string]any{
			"padding": strings.Repeat("settings_padding ", 200),
		},
	})
	insightsRaw, _ := json.Marshal(map[string]any{
		"cached":    false,
		"fetchedAt": "2026-12-13T13:48:41Z",
		"summary":   "ok",
		"accounts": map[string]any{
			"akun2": map[string]any{
				"pr": map[string]any{
					"ok":        true,
					"balance":   0.9789,
					"today":     0.9779,
					"paid":      12.34,
					"streak":    4,
					"fetchedAt": "2026-12-13T13:48:41Z",
					"days":      days,
					"recent":    strings.Repeat("x", 4000),
				},
				"kernel": map[string]any{
					"status":  "running",
					"running": true,
				},
			},
		},
	})
	versionRaw, _ := json.Marshal(map[string]any{
		"currentVersion":  "1.4.0",
		"latestVersion":   "1.4.0",
		"updateAvailable": false,
		"notes":           []string{strings.Repeat("release note ", 150)},
	})

	sum := domain.PrAutomationSummary{
		Reachable:   true,
		BaseURL:     "https://pr-automation.example.com",
		Status:      statusRaw,
		Insights:    insightsRaw,
		Version:     versionRaw,
		RecentLogs:  logs,
		CollectedAt: "2026-12-13T13:48:42Z",
	}

	rawPretty := mustJSON(sum)
	if len(rawPretty) < 10000 {
		t.Fatalf("expected raw PR summary to be > 10KB before compaction, got %d", len(rawPretty))
	}

	compact := mustCompactJSON(compactPrBotSummary(sum))
	if len(compact) >= MaxToolOutputChars {
		t.Fatalf("expected compact PR summary < %d chars, got %d: %s", MaxToolOutputChars, len(compact), compact)
	}
	for _, want := range []string{"0.9789", "akun2", "fetchedAt", "surfing"} {
		if !strings.Contains(compact, want) {
			t.Fatalf("expected compact PR summary to preserve %q, got: %s", want, compact)
		}
	}
}

func TestStorageBreakdownToolRegistrationAndHostMapping(t *testing.T) {
	reg := NewToolRegistry()
	RegisterBuiltinTools(reg, BuiltinDeps{})

	specs := reg.ListSpecs()
	found := false
	for _, s := range specs {
		if s.Name == "get_storage_breakdown" {
			found = true
			if s.RequiresConfirmation {
				t.Fatalf("expected get_storage_breakdown to be read-only (RequiresConfirmation=false)")
			}
			break
		}
	}
	if !found {
		t.Fatalf("expected get_storage_breakdown to be registered in builtin tools")
	}

	if hostPath, _, err := mapNeoliteHostPath("/var/log/nginx"); err != nil || hostPath != "/var/log/nginx" {
		t.Fatalf("expected /var/log/nginx mapping to succeed cleanly, got hostPath=%q err=%v", hostPath, err)
	}
	if _, _, err := mapNeoliteHostPath("/etc/passwd"); err == nil {
		t.Fatalf("expected /etc/passwd outside inspectable roots to be rejected")
	}
}

func TestGoogleSSEMidStreamErrorAndAbnormalFinishRecovery(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	_, _ = store.CreateProviderKey(ProviderGoogle, "G1", "AIzaFake1111111111", 0)

	var calls atomic.Int32
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "embedContent") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"embedding":{"values":[0.1,0.2]}}`))
			return
		}
		n := calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			// Simulate Gemini cutting off mid-sentence with MALFORMED_FUNCTION_CALL
			_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Total\"}]},\"finishReason\":\"MALFORMED_FUNCTION_CALL\"}]}\n\n")
			return
		}
		// Continuation call (without tools) completes cleanly with STOP
		_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"repository Anda 90 buah.\"}]},\"finishReason\":\"STOP\"}]}\n\n")
	}))
	defer googleSrv.Close()

	pool := NewProviderPool(store)
	pool.googleBaseURL = googleSrv.URL

	hub := agenthub.NewHub("test-secret")
	hubSrv := httptest.NewServer(http.HandlerFunc(hub.HandleWS))
	defer hubSrv.Close()
	wsURL := "ws" + strings.TrimPrefix(hubSrv.URL, "http") + "?deviceId=macbook"
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer test-secret")
	wsConn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("dial macbook ws failed: %v", err)
	}
	defer func() { _ = wsConn.Close() }()
	deadline := time.Now().Add(2 * time.Second)
	for !hub.Status().Connected && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !hub.Status().Connected {
		t.Fatal("macbook ws did not connect")
	}

	mem := NewMemoryManager(store, pool)
	reg := NewToolRegistry()
	orch := NewOrchestrator(store, pool, mem, reg, hub, nil)

	sess, err := store.CreateSession("Cutoff Recovery", "chat", "fast")
	if err != nil {
		t.Fatal(err)
	}

	msg, err := orch.RunChatTurn(context.Background(), sess.ID, "berapa repo github gw?", "fast", nil, "", func(StreamEvent) {})
	if err != nil {
		t.Fatalf("RunChatTurn failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 provider calls (initial + continuation), got %d", calls.Load())
	}
	if msg.Content != "Total repository Anda 90 buah." {
		t.Fatalf("expected merged recovered content, got %q", msg.Content)
	}

	// Verify mid-stream SSE error returns an error rather than silent truncation.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"error\":{\"code\":503,\"message\":\"upstream overloaded\"}}\n\n")
	}))
	defer errSrv.Close()
	pool.googleBaseURL = errSrv.URL
	if _, err := pool.StreamChat(context.Background(), TierT2Default, "sys", []ChatMessage{{Role: "user", Content: "hi"}}, nil, nil); err == nil {
		t.Fatalf("expected error on mid-stream SSE error frame, got nil")
	}
}

func TestChatMentionResolutionAndContextInjection(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	orch := NewOrchestrator(store, nil, NewMemoryManager(store, nil), NewToolRegistry(), nil, nil)

	// 1. Single @device mention overrides fallback activeDeviceID.
	singleDev := sanitizeMentions([]ChatMention{
		{Kind: "device", ID: "test-windows", Label: "Windows PC"},
		{Kind: "device", ID: "test-windows", Label: "dup"},
		{Kind: "invalid", ID: "ignored"},
	})
	if len(singleDev) != 1 {
		t.Fatalf("expected 1 sanitized mention, got %+v", singleDev)
	}
	if eff := resolveMentionEffectiveDeviceID(singleDev, "macbook"); eff != "test-windows" {
		t.Fatalf("expected effective device test-windows, got %q", eff)
	}
	sysDev := orch.buildSystemPromptWithMentions(nil, nil, DesktopModeAutoSafe, "", "test-windows", singleDev)
	if !strings.Contains(sysDev, "User-referenced targets (@mentions):") || !strings.Contains(sysDev, `device_id="test-windows"`) {
		t.Fatalf("expected @device mention context in system prompt, got:\n%s", sysDev)
	}

	// 2. Single @container mention resolves hosting deviceId.
	singleCtr := sanitizeMentions([]ChatMention{
		{Kind: "container", ID: "infra-postgres-1", Label: "infra-postgres-1", DeviceID: "neolite"},
	})
	if eff := resolveMentionEffectiveDeviceID(singleCtr, "macbook"); eff != "neolite" {
		t.Fatalf("expected container host neolite as effective device, got %q", eff)
	}
	sysCtr := orch.buildSystemPromptWithMentions(nil, nil, DesktopModeAutoSafe, "", "neolite", singleCtr)
	if !strings.Contains(sysCtr, `Docker Container `+"`@infra-postgres-1`"+` (name="infra-postgres-1", device_id="neolite")`) {
		t.Fatalf("expected @container mention context in system prompt, got:\n%s", sysCtr)
	}

	// 3. Multi-device @mentions keep fallback activeDeviceID instead of forcing one device.
	multi := sanitizeMentions([]ChatMention{
		{Kind: "device", ID: "macbook", Label: "MacBook"},
		{Kind: "container", ID: "infra-postgres-1", DeviceID: "neolite"},
	})
	if eff := resolveMentionEffectiveDeviceID(multi, "macbook"); eff != "macbook" {
		t.Fatalf("expected fallback macbook for multi-device mentions, got %q", eff)
	}
	sysMulti := orch.buildSystemPromptWithMentions(nil, nil, DesktopModeAutoSafe, "", "macbook", multi)
	if !strings.Contains(sysMulti, `device_id="macbook"`) || !strings.Contains(sysMulti, `device_id="neolite"`) {
		t.Fatalf("expected both mentioned devices in system prompt, got:\n%s", sysMulti)
	}
}
