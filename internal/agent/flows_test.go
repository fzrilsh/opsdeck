package agent

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"opsdeck/internal/agenthub"
	"opsdeck/internal/config"
)

// connectFakeMacAgent connects a mock MacBook agent over WebSocket to hub and
// responds to tool_call RPCs using toolHandler.
func connectFakeMacAgent(
	t *testing.T,
	hub *agenthub.Hub,
	secret string,
	axTrusted bool,
	scrTrusted bool,
	tools []agenthub.RemoteToolSpec,
	toolHandler func(toolName string, args json.RawMessage) (string, error),
) func() {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(hub.HandleWS))
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?deviceId=macbook"
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+secret)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		srv.Close()
		t.Fatalf("dial fake mac ws failed: %v", err)
	}

	regMsg := map[string]any{
		"type":                   "register_tools",
		"deviceId":               "macbook",
		"label":                  "Test MacBook",
		"username":               "testuser",
		"homeDir":                "/Users/testuser",
		"accessibilityTrusted":   axTrusted,
		"screenRecordingTrusted": scrTrusted,
		"tools":                  tools,
	}
	if err := conn.WriteJSON(regMsg); err != nil {
		_ = conn.Close()
		srv.Close()
		t.Fatalf("register fake mac failed: %v", err)
	}

	done := make(chan struct{})
	var writeMu sync.Mutex
	go func() {
		defer close(done)
		for {
			_, raw, rerr := conn.ReadMessage()
			if rerr != nil {
				return
			}
			var msg struct {
				Type     string          `json:"type"`
				ReqID    string          `json:"reqId"`
				ToolName string          `json:"toolName"`
				Args     json.RawMessage `json:"args"`
			}
			if json.Unmarshal(raw, &msg) != nil {
				continue
			}
			if msg.Type == "tool_call" && msg.ReqID != "" {
				go func(reqID, toolName string, args json.RawMessage) {
					var out string
					var terr error
					if toolHandler != nil {
						out, terr = toolHandler(toolName, args)
					} else {
						out = `{"ok":true}`
					}
					resp := map[string]any{
						"type":  "tool_result",
						"reqId": reqID,
					}
					if terr != nil {
						resp["ok"] = false
						resp["error"] = terr.Error()
					} else {
						resp["ok"] = true
						resp["content"] = out
					}
					writeMu.Lock()
					_ = conn.WriteJSON(resp)
					writeMu.Unlock()
				}(msg.ReqID, msg.ToolName, msg.Args)
			}
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for (!hub.Status().Connected || hub.DeviceRegistration() == nil) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !hub.Status().Connected || hub.DeviceRegistration() == nil {
		_ = conn.Close()
		srv.Close()
		t.Fatalf("fake mac did not connect/register")
	}
	time.Sleep(20 * time.Millisecond)

	return func() {
		_ = conn.Close()
		<-done
		srv.Close()
	}
}

func TestDesktopFlowsCRUDAndHybridSearch(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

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
		if strings.Contains(text, "whatsapp") || strings.Contains(text, "chat") || strings.Contains(text, "pesan") {
			vec = []float32{1.0, 0.0, 0.0}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"embedding": map[string]any{"values": vec},
		})
	}))
	defer embedSrv.Close()

	_, _ = store.CreateProviderKey(ProviderGoogle, "EmbedKey", "AIzaFakeEmbedKey123", 0)
	pool := NewProviderPool(store)
	pool.googleBaseURL = embedSrv.URL
	fm := NewFlowManager(store, pool)

	ctx := context.Background()
	f1, err := fm.Save(ctx, DesktopFlow{
		Name:        "WhatsApp Send Message",
		Description: "Open WhatsApp, search contact, type message, and send.",
		AppName:     "WhatsApp",
		AppBundleID: "net.whatsapp.WhatsApp",
		Params:      []string{"contact", "message"},
		Steps: []DesktopFlowStep{
			{Action: "open_app", App: "WhatsApp"},
			{Action: "type", Locator: &SemanticLocator{Placeholder: "Search"}, TextTemplate: "{{contact}}"},
			{Action: "key", Chord: []string{"Return"}, Risky: true},
		},
		SuccessCount: 3,
	})
	if err != nil {
		t.Fatalf("Save f1 failed: %v", err)
	}
	if !f1.HasVector || f1.StepCount != 3 {
		t.Fatalf("expected vector + 3 steps on f1, got %+v", f1)
	}

	f2, err := fm.Save(ctx, DesktopFlow{
		Name:        "Xcode Clean Build",
		Description: "Run clean build in Xcode.",
		AppName:     "Xcode",
		AppBundleID: "com.apple.dt.Xcode",
		Params:      []string{},
		Steps: []DesktopFlowStep{
			{Action: "open_app", App: "Xcode"},
			{Action: "key", Chord: []string{"Command", "Shift", "K"}},
		},
	})
	if err != nil {
		t.Fatalf("Save f2 failed: %v", err)
	}

	// Read back and list
	got, err := store.GetDesktopFlow(f1.ID)
	if err != nil || got.Name != "WhatsApp Send Message" || len(got.Params) != 2 {
		t.Fatalf("unexpected GetDesktopFlow: %+v err=%v", got, err)
	}
	list, err := store.ListDesktopFlows(20)
	if err != nil || len(list) != 2 {
		t.Fatalf("expected 2 flows, got %d err=%v", len(list), err)
	}

	// Hybrid search: noisy punctuation + semantic vector match ("kirim pesan")
	hits, err := fm.Search(ctx, "kirim pesan!! (whatsapp?)", 3)
	if err != nil || len(hits) == 0 || hits[0].ID != f1.ID {
		t.Fatalf("expected WhatsApp flow first via hybrid search, got: %+v err=%v", hits, err)
	}

	// Semantic-only match (no FTS keyword overlap: "chat" -> vector matches f1)
	hitsVec, err := fm.Search(ctx, "chat", 3)
	if err != nil || len(hitsVec) == 0 || hitsVec[0].ID != f1.ID {
		t.Fatalf("expected WhatsApp flow via vector similarity for 'chat', got: %+v err=%v", hitsVec, err)
	}

	// Increment outcome & update steps
	if err := store.IncrementDesktopFlowOutcome(f1.ID, true); err != nil {
		t.Fatalf("IncrementDesktopFlowOutcome failed: %v", err)
	}
	updated, _ := store.GetDesktopFlow(f1.ID)
	if updated.SuccessCount != 4 {
		t.Fatalf("expected successCount=4, got %d", updated.SuccessCount)
	}

	// Delete f2 (also verifies FTS5 delete trigger works cleanly)
	if err := store.DeleteDesktopFlow(f2.ID); err != nil {
		t.Fatalf("DeleteDesktopFlow f2 failed: %v", err)
	}
	if _, err := store.GetDesktopFlow(f2.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows after delete, got %v", err)
	}
	if err := store.DeleteDesktopFlow("nonexistent"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows on missing delete, got %v", err)
	}
}

func TestFlowsAndStatusHTTPEndpoints(t *testing.T) {
	dataDir := t.TempDir()
	hub := agenthub.NewHub("secret123")
	handler, err := NewSystem(BuiltinDeps{
		Config: config.ServerConfig{DataDir: dataDir},
		Hub:    hub,
	}, nil)
	if err != nil {
		t.Fatalf("NewSystem failed: %v", err)
	}
	defer func() { _ = handler.Close() }()

	cleanupMac := connectFakeMacAgent(t, hub, "secret123", true, false, nil, nil)
	defer cleanupMac()

	mux := http.NewServeMux()
	handler.RegisterRoutes(mux, func(fn http.HandlerFunc) http.Handler { return fn })

	// 1. /api/agent/status exposes accessibilityTrusted & screenRecordingTrusted
	stReq := httptest.NewRequest(http.MethodGet, "/api/agent/status", nil)
	stRec := httptest.NewRecorder()
	mux.ServeHTTP(stRec, stReq)
	if stRec.Code != http.StatusOK {
		t.Fatalf("status returned %d: %s", stRec.Code, stRec.Body.String())
	}
	var st map[string]any
	_ = json.Unmarshal(stRec.Body.Bytes(), &st)
	if st["accessibilityTrusted"] != true || st["screenRecordingTrusted"] != false || st["macConnected"] != true {
		t.Fatalf("unexpected status flags: %+v", st)
	}

	// 2. GET /api/agent/flows returns [] when empty
	flReq := httptest.NewRequest(http.MethodGet, "/api/agent/flows", nil)
	flRec := httptest.NewRecorder()
	mux.ServeHTTP(flRec, flReq)
	if flRec.Code != http.StatusOK || !strings.Contains(flRec.Body.String(), `"flows":[]`) {
		t.Fatalf("expected 200 with empty flows array, got %d: %s", flRec.Code, flRec.Body.String())
	}

	// Save a flow and verify GET + DELETE
	saved, err := handler.flows.Save(context.Background(), DesktopFlow{
		Name:    "Open Notes",
		AppName: "Notes",
		Steps:   []DesktopFlowStep{{Action: "open_app", App: "Notes"}},
	})
	if err != nil {
		t.Fatalf("Save flow failed: %v", err)
	}

	flRec2 := httptest.NewRecorder()
	mux.ServeHTTP(flRec2, httptest.NewRequest(http.MethodGet, "/api/agent/flows?q=Notes", nil))
	if flRec2.Code != http.StatusOK || !strings.Contains(flRec2.Body.String(), saved.ID) {
		t.Fatalf("expected flow in GET /api/agent/flows?q=Notes, got %d: %s", flRec2.Code, flRec2.Body.String())
	}

	delRec := httptest.NewRecorder()
	mux.ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, "/api/agent/flows/"+saved.ID, nil))
	if delRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on DELETE flow, got %d: %s", delRec.Code, delRec.Body.String())
	}

	delMissing := httptest.NewRecorder()
	mux.ServeHTTP(delMissing, httptest.NewRequest(http.MethodDelete, "/api/agent/flows/"+saved.ID, nil))
	if delMissing.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on second DELETE flow, got %d", delMissing.Code)
	}
}

func TestAutoSaveFlowOnlyOnCleanSuccessAndSelfHealPatch(t *testing.T) {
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

	tools := []agenthub.RemoteToolSpec{
		{Name: "mac_open_app_or_url", Description: "Open app"},
		{Name: "desktop_observe_ui", Description: "Observe AX tree"},
		{Name: "desktop_act", Description: "Act on UI"},
		{Name: "desktop_run_flow", Description: "Run flow"},
	}

	var returnNeedsHeal atomic.Bool
	cleanupMac := connectFakeMacAgent(t, hub, "secret", true, true, tools, func(name string, raw json.RawMessage) (string, error) {
		switch name {
		case "mac_open_app_or_url":
			return `{"ok":true,"ready":true,"appName":"WhatsApp","bundleId":"net.whatsapp.WhatsApp"}`, nil
		case "desktop_observe_ui":
			return `{"ok":true,"frontmostApp":"WhatsApp","frontmostBundleId":"net.whatsapp.WhatsApp","elements":[{"ref":"e1","role":"AXTextField","label":"Search","placeholder":"Search","boundsNorm":{"x":0.1,"y":0.1,"w":0.2,"h":0.04},"locator":{"appBundleId":"net.whatsapp.WhatsApp","role":"AXTextField","placeholder":"Search"}},{"ref":"e2","role":"AXTextField","label":"Message","placeholder":"Type a message","boundsNorm":{"x":0.4,"y":0.9,"w":0.4,"h":0.05},"locator":{"appBundleId":"net.whatsapp.WhatsApp","role":"AXTextField","placeholder":"Type a message"}}]}`, nil
		case "desktop_act":
			var a desktopActArgs
			_ = json.Unmarshal(raw, &a)
			return fmt.Sprintf(`{"ok":true,"action":%q,"screenChanged":true,"pausedByUser":false,"targetBoundsNorm":{"x":0.4,"y":0.9,"w":0.2,"h":0.05},"deltaUI":{"frontmostApp":"WhatsApp","frontmostBundleId":"net.whatsapp.WhatsApp"}}`, a.Action), nil
		case "desktop_run_flow":
			if returnNeedsHeal.Load() {
				return `{"ok":false,"status":"needs_heal","completedSteps":1,"failedStepIndex":1,"reason":"Search input moved","currentUI":{"frontmostApp":"WhatsApp","frontmostBundleId":"net.whatsapp.WhatsApp","elements":[{"ref":"e9","role":"AXSearchField","label":"Find chat","placeholder":"Find chat","boundsNorm":{"x":0.12,"y":0.12,"w":0.2,"h":0.04},"locator":{"appBundleId":"net.whatsapp.WhatsApp","role":"AXSearchField","identifier":"new_search_id","placeholder":"Find chat"}}]}}`, nil
			}
			return `{"ok":true,"status":"completed","completedSteps":2}`, nil
		default:
			return `{"ok":true}`, nil
		}
	})
	defer cleanupMac()

	var stepSeq atomic.Int32
	var scenario atomic.Value
	scenario.Store("success_flow")

	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "embedContent") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"embedding":{"values":[0.2,0.8,0.1]}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		n := stepSeq.Add(1)
		sc := scenario.Load().(string)
		switch sc {
		case "success_flow":
			switch n {
			case 1:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"mac_open_app_or_url","args":{"target":"WhatsApp"}}}]}}]}`+"\n\n")
			case 2:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_observe_ui","args":{}}}]}}]}`+"\n\n")
			case 3:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_act","args":{"action":"type","ref":"e1","text":"Juan"}}}]}}]}`+"\n\n")
			case 4:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_act","args":{"action":"type","ref":"e2","text":"otw kampus"}}}]}}]}`+"\n\n")
			default:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"text":"Pesan ke Juan sudah siap."}],"role":"model"},"finishReason":"STOP"}]}`+"\n\n")
			}
		case "single_step":
			if n == 1 {
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"mac_open_app_or_url","args":{"target":"WhatsApp"}}}]}}]}`+"\n\n")
			} else {
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"text":"WhatsApp dibuka."}],"role":"model"},"finishReason":"STOP"}]}`+"\n\n")
			}
		case "failed_mid_turn":
			if n == 1 {
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"mac_open_app_or_url","args":{"target":"WhatsApp"}}}]}}]}`+"\n\n")
			} else if n == 2 {
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_act","args":{"action":"click","x":0.2,"y":0.2}}}]}}]}`+"\n\n")
			} else {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
			}
		case "self_heal":
			switch n {
			case 1:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_run_flow","args":{"flow_id":"flow_heal_target","params":{"contact":"Juan"}}}}]}}]}`+"\n\n")
			case 2:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_act","args":{"action":"type","ref":"e9","text":"Juan"}}}]}}]}`+"\n\n")
			default:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"text":"Flow healed and completed."}],"role":"model"},"finishReason":"STOP"}]}`+"\n\n")
			}
		}
	}))
	defer googleSrv.Close()

	kView, _ := handler.store.CreateProviderKey(ProviderGoogle, "G1", "AIzaFake111", 0)
	handler.pool.googleBaseURL = googleSrv.URL

	// 1. Failed mid-turn (>=2 steps ran, then LLM errors) -> MUST NOT save flow
	sessFail, _ := handler.store.CreateSession("Fail Turn", "chat", "fast")
	scenario.Store("failed_mid_turn")
	stepSeq.Store(0)
	_, err = handler.orchestrator.RunChatTurn(context.Background(), sessFail.ID, "buka whatsapp", "fast", nil, DesktopModeAutoSafe, func(StreamEvent) {})
	if err == nil {
		t.Fatalf("expected error on failed mid-turn")
	}
	handler.pool.ClearKeyCooldowns(kView.ID)
	flowsAfterFail, _ := handler.store.ListDesktopFlows(20)
	if len(flowsAfterFail) != 0 {
		t.Fatalf("expected 0 flows after failed turn, got %+v", flowsAfterFail)
	}

	// 2. Single desktop step (<2 steps) -> MUST NOT save flow
	sessSingle, _ := handler.store.CreateSession("Single Step", "chat", "fast")
	scenario.Store("single_step")
	stepSeq.Store(0)
	_, err = handler.orchestrator.RunChatTurn(context.Background(), sessSingle.ID, "buka whatsapp", "fast", nil, DesktopModeAutoSafe, func(StreamEvent) {})
	if err != nil {
		t.Fatalf("single_step turn failed: %v", err)
	}
	flowsAfterSingle, _ := handler.store.ListDesktopFlows(20)
	if len(flowsAfterSingle) != 0 {
		t.Fatalf("expected 0 flows after 1-step turn, got %+v", flowsAfterSingle)
	}

	// 3. Successful >=2-step turn -> MUST distill {{contact}} & {{message}}, save flow, and emit flow_saved
	sessOK, _ := handler.store.CreateSession("Success Flow", "chat", "fast")
	scenario.Store("success_flow")
	stepSeq.Store(0)
	var sawFlowSaved bool
	var sawClear bool
	_, err = handler.orchestrator.RunChatTurn(context.Background(), sessOK.ID, "kirim pesan ke Juan otw kampus di WhatsApp", "fast", nil, DesktopModeAutoSafe, func(ev StreamEvent) {
		if ev.Type == "flow_saved" {
			sawFlowSaved = true
		}
		if ev.Type == "desktop_target" {
			if dt, ok := ev.Data.(DesktopTargetEvent); ok && dt.Phase == "clear" {
				sawClear = true
			}
		}
	})
	if err != nil {
		t.Fatalf("success_flow turn failed: %v", err)
	}
	if !sawFlowSaved || !sawClear {
		t.Fatalf("expected flow_saved (%v) and desktop_target clear (%v)", sawFlowSaved, sawClear)
	}
	savedFlows, _ := handler.store.ListDesktopFlows(20)
	if len(savedFlows) != 1 {
		t.Fatalf("expected 1 saved flow, got %d", len(savedFlows))
	}
	sf := savedFlows[0]
	stepsJSON, _ := json.Marshal(sf.Steps)
	if !strings.Contains(string(stepsJSON), "{{contact}}") || !strings.Contains(string(stepsJSON), "{{message}}") {
		t.Fatalf("expected distilled {{contact}} and {{message}} templates in steps, got %s", string(stepsJSON))
	}

	// 4. Self-healing flow patch: desktop_run_flow returns needs_heal at index 1, LLM heals with e9,
	// turn succeeds -> existing flow's step 1 gets patched with new_search_id and successCount increments!
	_, err = handler.store.UpsertDesktopFlow(DesktopFlow{
		ID:          "flow_heal_target",
		Name:        "WhatsApp Search Contact",
		AppName:     "WhatsApp",
		AppBundleID: "net.whatsapp.WhatsApp",
		Params:      []string{"contact"},
		Steps: []DesktopFlowStep{
			{Action: "open_app", App: "WhatsApp"},
			{Action: "type", Locator: &SemanticLocator{Identifier: "old_broken_id"}, TextTemplate: "{{contact}}"},
		},
		SuccessCount: 2,
	}, nil)
	if err != nil {
		t.Fatalf("seed heal flow failed: %v", err)
	}

	returnNeedsHeal.Store(true)
	sessHeal, _ := handler.store.CreateSession("Heal Turn", "chat", "fast")
	scenario.Store("self_heal")
	stepSeq.Store(0)
	var healedEvent FlowSavedEvent
	_, err = handler.orchestrator.RunChatTurn(context.Background(), sessHeal.ID, "cari Juan di WhatsApp", "fast", nil, DesktopModeAutoSafe, func(ev StreamEvent) {
		if ev.Type == "flow_saved" {
			if fs, ok := ev.Data.(FlowSavedEvent); ok {
				healedEvent = fs
			}
		}
	})
	if err != nil {
		t.Fatalf("self_heal turn failed: %v", err)
	}
	if !healedEvent.Updated || healedEvent.ID != "flow_heal_target" {
		t.Fatalf("expected flow_saved updated=true for flow_heal_target, got %+v", healedEvent)
	}
	patched, err := handler.store.GetDesktopFlow("flow_heal_target")
	if err != nil {
		t.Fatalf("GetDesktopFlow failed: %v", err)
	}
	if patched.SuccessCount != 3 || len(patched.Steps) != 2 {
		t.Fatalf("expected patched successCount=3 and 2 steps, got %+v", patched)
	}
	if patched.Steps[1].Locator == nil || patched.Steps[1].Locator.Identifier != "new_search_id" || patched.Steps[1].TextTemplate != "{{contact}}" {
		t.Fatalf("expected step 1 patched with new_search_id and {{contact}}, got %+v", patched.Steps[1])
	}
}

func TestOptionARiskyClassifierAndConfirmRiskyFlowResume(t *testing.T) {
	// Unit checks on classifyDesktopActRisk
	sendElem := &ObservedUIElement{Ref: "e5", Label: "Send Message", BoundsNorm: &NormBounds{X: 0.8, Y: 0.9, W: 0.1, H: 0.04}}
	if risky, _ := classifyDesktopActRisk(DesktopModeAutoSafe, desktopActArgs{Action: "click", Ref: "e5"}, sendElem, "WhatsApp", "net.whatsapp.WhatsApp"); !risky {
		t.Fatalf("expected clicking Send Message to be risky in auto_safe")
	}

	safeElem := &ObservedUIElement{Ref: "e2", Label: "Search Chats"}
	if risky, _ := classifyDesktopActRisk(DesktopModeAutoSafe, desktopActArgs{Action: "click", Ref: "e2"}, safeElem, "WhatsApp", "net.whatsapp.WhatsApp"); risky {
		t.Fatalf("expected clicking Search Chats to be safe in auto_safe")
	}

	if risky, _ := classifyDesktopActRisk(DesktopModeAutoSafe, desktopActArgs{Action: "key", Chord: []string{"Return"}}, nil, "WhatsApp", "net.whatsapp.WhatsApp"); !risky {
		t.Fatalf("expected Return in WhatsApp to be risky in auto_safe")
	}
	if risky, _ := classifyDesktopActRisk(DesktopModeAutoSafe, desktopActArgs{Action: "key", Chord: []string{"Return"}}, nil, "Safari", "com.apple.Safari"); risky {
		t.Fatalf("expected Return in Safari to be safe in auto_safe")
	}
	if risky, _ := classifyDesktopActRisk(DesktopModeStepConfirm, desktopActArgs{Action: "click", Ref: "e2"}, safeElem, "Safari", "com.apple.Safari"); !risky {
		t.Fatalf("expected click to require confirmation in step_confirm")
	}
	if risky, _ := classifyDesktopActRisk(DesktopModeStepConfirm, desktopActArgs{Action: "wait"}, nil, "Safari", "com.apple.Safari"); risky {
		t.Fatalf("expected wait to stay automatic even in step_confirm")
	}

	// Integration test: desktop_run_flow confirm_risky -> 1x confirm -> re-invoke with approve_risky:true, start_index:2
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

	var flowCalls atomic.Int32
	var resumedWithApprove atomic.Bool
	var resumedStartIdx int

	tools := []agenthub.RemoteToolSpec{
		{Name: "desktop_run_flow", Description: "Run flow"},
	}
	cleanupMac := connectFakeMacAgent(t, hub, "secret", true, true, tools, func(name string, raw json.RawMessage) (string, error) {
		if name != "desktop_run_flow" {
			return `{"ok":true}`, nil
		}
		var req struct {
			ApproveRisky bool `json:"approve_risky"`
			StartIndex   int  `json:"start_index"`
		}
		_ = json.Unmarshal(raw, &req)
		c := flowCalls.Add(1)
		if c == 1 {
			return `{"ok":true,"status":"confirm_risky","completedSteps":2,"pendingStepIndex":2,"pendingStepSummary":"Click Send button","targetBoundsNorm":{"x":0.82,"y":0.91,"w":0.08,"h":0.04},"targetLabel":"Send"}`, nil
		}
		resumedWithApprove.Store(req.ApproveRisky)
		resumedStartIdx = req.StartIndex
		return `{"ok":true,"status":"completed","completedSteps":3,"totalSteps":3}`, nil
	})
	defer cleanupMac()

	_, err = handler.store.UpsertDesktopFlow(DesktopFlow{
		ID:      "flow_send_wa",
		Name:    "WhatsApp Send",
		AppName: "WhatsApp",
		Params:  []string{"contact", "message"},
		Steps: []DesktopFlowStep{
			{Action: "open_app", App: "WhatsApp"},
			{Action: "type", TextTemplate: "{{message}}"},
			{Action: "click", Locator: &SemanticLocator{Label: "Send"}, Risky: true},
		},
	}, nil)
	if err != nil {
		t.Fatalf("seed flow failed: %v", err)
	}

	var llmStep atomic.Int32
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "embedContent") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"embedding":{"values":[0.1,0.2,0.3]}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if llmStep.Add(1) == 1 {
			_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_run_flow","args":{"flow_id":"flow_send_wa","params":{"contact":"Juan","message":"halo"}}}}]}}]}`+"\n\n")
			return
		}
		_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"text":"Pesan terkirim."}],"role":"model"},"finishReason":"STOP"}]}`+"\n\n")
	}))
	defer googleSrv.Close()

	_, _ = handler.store.CreateProviderKey(ProviderGoogle, "G1", "AIzaFake111", 0)
	handler.pool.googleBaseURL = googleSrv.URL

	sess, _ := handler.store.CreateSession("Confirm Risky Flow", "chat", "fast")
	var sawConfirmPendingTarget bool
	var sawConfirmationReq bool

	msg, err := handler.orchestrator.RunChatTurn(context.Background(), sess.ID, "kirim halo ke Juan", "fast", nil, DesktopModeAutoSafe, func(ev StreamEvent) {
		if ev.Type == "desktop_target" {
			if dt, ok := ev.Data.(DesktopTargetEvent); ok && dt.Phase == "confirm_pending" && dt.BoundsNorm != nil {
				sawConfirmPendingTarget = true
			}
		}
		if ev.Type == "confirmation_required" {
			if req, ok := ev.Data.(ConfirmationRequest); ok {
				sawConfirmationReq = true
				go func() {
					_ = handler.registry.ResolveConfirmation(req.ApprovalID, true, nil)
				}()
			}
		}
	})
	if err != nil {
		t.Fatalf("RunChatTurn failed: %v", err)
	}
	if !sawConfirmPendingTarget || !sawConfirmationReq {
		t.Fatalf("expected confirm_pending desktop_target (%v) and confirmation_required (%v)", sawConfirmPendingTarget, sawConfirmationReq)
	}
	if flowCalls.Load() != 2 || !resumedWithApprove.Load() || resumedStartIdx != 2 {
		t.Fatalf("expected 2 desktop_run_flow calls resuming with approve_risky=true start_index=2; got calls=%d approve=%v idx=%d",
			flowCalls.Load(), resumedWithApprove.Load(), resumedStartIdx)
	}
	if msg.Content != "Pesan terkirim." {
		t.Fatalf("unexpected final reply: %q", msg.Content)
	}
}

func TestRepeatGuardAndNoProgressGuard(t *testing.T) {
	for _, tc := range []struct {
		name          string
		screenChanged bool
		wantMaxCalls  int32
		wantSubstr    string
	}{
		{
			name:          "repeat_guard_4_identical",
			screenChanged: true,
			wantMaxCalls:  4,
			wantSubstr:    "4 consecutive identical actions",
		},
		{
			name:          "no_progress_guard_3_ineffective",
			screenChanged: false,
			wantMaxCalls:  3,
			wantSubstr:    "3 consecutive actions produced no screen change",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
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

			var actCalls atomic.Int32
			cleanupMac := connectFakeMacAgent(t, hub, "secret", true, true, []agenthub.RemoteToolSpec{
				{Name: "desktop_act", Description: "Act"},
			}, func(name string, raw json.RawMessage) (string, error) {
				n := actCalls.Add(1)
				return fmt.Sprintf(`{"ok":true,"action":"click","screenChanged":%v,"pausedByUser":false,"callNum":%d}`, tc.screenChanged, n), nil
			})
			defer cleanupMac()

			var llmCalls atomic.Int32
			googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				n := llmCalls.Add(1)
				if tc.screenChanged {
					// Identical desktop_act call every step
					_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_act","args":{"action":"click","x":0.5,"y":0.5}}}]}}]}`+"\n\n")
				} else {
					// Distinct coordinates each step, but screenChanged:false every time
					_, _ = fmt.Fprintf(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_act","args":{"action":"click","x":0.%d,"y":0.5}}}]}}]}`, n)
					_, _ = fmt.Fprint(w, "\n\n")
				}
			}))
			defer googleSrv.Close()

			_, _ = handler.store.CreateProviderKey(ProviderGoogle, "G1", "AIzaFake111", 0)
			handler.pool.googleBaseURL = googleSrv.URL

			sess, _ := handler.store.CreateSession(tc.name, "chat", "fast")
			msg, err := handler.orchestrator.RunChatTurn(context.Background(), sess.ID, "klik tombol", "fast", nil, DesktopModeAutoSafe, func(StreamEvent) {})
			if err != nil {
				t.Fatalf("RunChatTurn failed: %v", err)
			}
			if actCalls.Load() != tc.wantMaxCalls {
				t.Fatalf("expected %d desktop_act calls before guard stop, got %d", tc.wantMaxCalls, actCalls.Load())
			}
			if !strings.Contains(msg.Content, tc.wantSubstr) {
				t.Fatalf("expected guard message containing %q, got %q", tc.wantSubstr, msg.Content)
			}
			// Guard-stopped turns must NEVER save flows
			flows, _ := handler.store.ListDesktopFlows(10)
			if len(flows) != 0 {
				t.Fatalf("expected 0 saved flows on guard-stopped turn, got %d", len(flows))
			}
		})
	}
}

func TestProviderToolImages2FrameSlidingWindowAndSkipGroq(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	// Put Groq FIRST in T2_DEFAULT to verify StreamChat skips Groq when tool Images are present!
	if err := store.SetSetting("agent_config", `{"pools":{"T2_DEFAULT":[{"provider":"groq","model":"openai/gpt-oss-20b"},{"provider":"google","model":"gemini-3.5-flash-lite"}]}}`); err != nil {
		t.Fatalf("SetSetting failed: %v", err)
	}

	var groqHits atomic.Int32
	groqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		groqHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"groq\"}}]}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer groqSrv.Close()

	var capturedGoogleBody string
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capturedGoogleBody = string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"saw last 2 frames\"}]},\"finishReason\":\"STOP\"}]}\n\n")
	}))
	defer googleSrv.Close()

	_, _ = store.CreateProviderKey(ProviderGroq, "Q1", "gsk_test_123", 0)
	_, _ = store.CreateProviderKey(ProviderGoogle, "G1", "AIzaFake123", 0)

	pool := NewProviderPool(store)
	pool.groqBaseURL = groqSrv.URL
	pool.googleBaseURL = googleSrv.URL

	img1 := []byte("frame-1-bytes")
	img2 := []byte("frame-2-bytes")
	img3 := []byte("frame-3-bytes")

	msgs := []ChatMessage{
		{Role: "user", Content: "observe screen"},
		{Role: "assistant", ToolCalls: []ToolCallRecord{{ID: "c1", Name: "desktop_observe_screen"}}},
		{Role: "tool", ToolCallID: "c1", ToolName: "desktop_observe_screen", Content: `{"visionOnly":true}`, Images: []PromptAttachment{{MimeType: "image/jpeg", Kind: "image", Data: img1}}},
		{Role: "assistant", ToolCalls: []ToolCallRecord{{ID: "c2", Name: "desktop_observe_screen"}}},
		{Role: "tool", ToolCallID: "c2", ToolName: "desktop_observe_screen", Content: `{"visionOnly":true}`, Images: []PromptAttachment{{MimeType: "image/jpeg", Kind: "image", Data: img2}}},
		{Role: "assistant", ToolCalls: []ToolCallRecord{{ID: "c3", Name: "desktop_observe_screen"}}},
		{Role: "tool", ToolCallID: "c3", ToolName: "desktop_observe_screen", Content: `{"visionOnly":true}`, Images: []PromptAttachment{{MimeType: "image/jpeg", Kind: "image", Data: img3}}},
	}

	res, err := pool.StreamChat(context.Background(), TierT2Default, "sys", msgs, nil, nil)
	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}
	if res.Provider != ProviderGoogle || groqHits.Load() != 0 {
		t.Fatalf("expected Groq skipped (0 hits, got %d) and routed to Google (got %s)", groqHits.Load(), res.Provider)
	}

	b1 := base64.StdEncoding.EncodeToString(img1)
	b2 := base64.StdEncoding.EncodeToString(img2)
	b3 := base64.StdEncoding.EncodeToString(img3)
	if strings.Contains(capturedGoogleBody, b1) {
		t.Fatalf("expected frame 1 omitted from inline_data, but found in payload")
	}
	if !strings.Contains(capturedGoogleBody, "[Earlier screenshot omitted to save tokens]") {
		t.Fatalf("expected omitted note for frame 1 in payload: %s", capturedGoogleBody)
	}
	if !strings.Contains(capturedGoogleBody, b2) || !strings.Contains(capturedGoogleBody, b3) {
		t.Fatalf("expected last 2 frames (frame 2 and frame 3) included in Google payload")
	}

	// Verify extractVisionOnlyMedia strips mediaBase64 and keeps metadata without creating user attachment
	rawObs := fmt.Sprintf(`{"ok":true,"mediaBase64":%q,"mimeType":"image/jpeg","frontmostApp":"Packet Tracer","visionOnly":true}`, b1)
	cleaned, vImg, ok := extractVisionOnlyMedia(rawObs)
	if !ok || vImg == nil || !bytes.Equal(vImg.Data, img1) {
		t.Fatalf("expected visionOnly extraction, ok=%v vImg=%+v", ok, vImg)
	}
	if strings.Contains(cleaned, b1) || !strings.Contains(cleaned, "Packet Tracer") {
		t.Fatalf("expected mediaBase64 stripped while preserving frontmostApp, got: %s", cleaned)
	}
}

func TestCancelSessionEndpointAbortsTurnAndDispatchesDesktopAbort(t *testing.T) {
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

	toolStarted := make(chan struct{})
	abortCh := make(chan struct{})
	var abortOnce sync.Once
	var abortDispatched atomic.Bool

	cleanupMac := connectFakeMacAgent(t, hub, "secret", true, true, []agenthub.RemoteToolSpec{
		{Name: "desktop_act", Description: "Act"},
		{Name: "desktop_abort", Description: "Abort"},
	}, func(name string, raw json.RawMessage) (string, error) {
		if name == "desktop_abort" {
			abortDispatched.Store(true)
			abortOnce.Do(func() { close(abortCh) })
			return `{"ok":true,"aborted":true}`, nil
		}
		if name == "desktop_act" {
			close(toolStarted)
			select {
			case <-abortCh:
				return `{"ok":false,"pausedByUser":true}`, nil
			case <-time.After(5 * time.Second):
				return `{"ok":true}`, nil
			}
		}
		return `{"ok":true}`, nil
	})
	defer cleanupMac()

	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "embedContent") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"embedding":{"values":[0.1,0.2,0.3]}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_act","args":{"action":"wait","wait_ms":5000}}}]}}]}`+"\n\n")
	}))
	defer googleSrv.Close()

	_, _ = handler.store.CreateProviderKey(ProviderGoogle, "G1", "AIzaFake111", 0)
	handler.pool.googleBaseURL = googleSrv.URL

	sess, _ := handler.store.CreateSession("Cancel Turn", "chat", "fast")

	mux := http.NewServeMux()
	handler.RegisterRoutes(mux, func(fn http.HandlerFunc) http.Handler { return fn })

	turnDone := make(chan error, 1)
	go func() {
		_, rerr := handler.orchestrator.RunChatTurn(context.Background(), sess.ID, "tunggu lama", "fast", nil, DesktopModeAutoSafe, func(StreamEvent) {})
		turnDone <- rerr
	}()

	select {
	case <-toolStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for desktop_act to start")
	}

	cancelRec := httptest.NewRecorder()
	mux.ServeHTTP(cancelRec, httptest.NewRequest(http.MethodPost, "/api/agent/sessions/"+sess.ID+"/cancel", nil))
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("expected 200 from /cancel, got %d: %s", cancelRec.Code, cancelRec.Body.String())
	}
	var cResp struct {
		OK        bool `json:"ok"`
		Cancelled bool `json:"cancelled"`
	}
	_ = json.Unmarshal(cancelRec.Body.Bytes(), &cResp)
	if !cResp.OK || !cResp.Cancelled {
		t.Fatalf("expected ok=true cancelled=true, got %+v", cResp)
	}
	if !abortDispatched.Load() {
		t.Fatalf("expected desktop_abort dispatched to macbook via hub")
	}

	select {
	case rerr := <-turnDone:
		if rerr == nil {
			t.Fatalf("expected cancelled turn to return non-nil error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cancelled turn to exit")
	}
}

func TestStepConfirmRiskyDesktopActRejectionAnd20StepLimit(t *testing.T) {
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

	var actExecuted atomic.Int32
	cleanupMac := connectFakeMacAgent(t, hub, "secret", true, true, []agenthub.RemoteToolSpec{
		{Name: "desktop_observe_ui", Description: "Observe"},
		{Name: "desktop_act", Description: "Act"},
	}, func(name string, raw json.RawMessage) (string, error) {
		if name == "desktop_observe_ui" {
			return `{"ok":true,"frontmostApp":"WhatsApp","frontmostBundleId":"net.whatsapp.WhatsApp","elements":[{"ref":"e1","role":"AXTextField","label":"Search","boundsNorm":{"x":0.1,"y":0.1,"w":0.2,"h":0.04}},{"ref":"e5","role":"AXButton","label":"Send","boundsNorm":{"x":0.8,"y":0.9,"w":0.1,"h":0.04}}]}`, nil
		}
		if name == "desktop_act" {
			n := actExecuted.Add(1)
			return fmt.Sprintf(`{"ok":true,"action":"click","screenChanged":true,"pausedByUser":false,"n":%d}`, n), nil
		}
		return `{"ok":true}`, nil
	})
	defer cleanupMac()

	var scenario atomic.Value
	var llmStep atomic.Int32
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "embedContent") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"embedding":{"values":[0.1,0.2,0.3]}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		n := llmStep.Add(1)
		switch scenario.Load().(string) {
		case "step_confirm_safe_click":
			switch n {
			case 1:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_observe_ui","args":{}}}]}}]}`+"\n\n")
			case 2:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_act","args":{"action":"click","ref":"e1"}}}]}}]}`+"\n\n")
			default:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"text":"Clicked Search after step confirm."}],"role":"model"},"finishReason":"STOP"}]}`+"\n\n")
			}
		case "auto_safe_reject_send":
			switch n {
			case 1:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_observe_ui","args":{}}}]}}]}`+"\n\n")
			case 2:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_act","args":{"action":"click","ref":"e5"}}}]}}]}`+"\n\n")
			default:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"text":"Cancelled Send per user request."}],"role":"model"},"finishReason":"STOP"}]}`+"\n\n")
			}
		case "desktop_14_steps":
			if n <= 14 {
				_, _ = fmt.Fprintf(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_act","args":{"action":"click","x":0.%02d,"y":0.5}}}]}}]}`, n)
				_, _ = fmt.Fprint(w, "\n\n")
			} else {
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"text":"Completed 14 desktop steps."}],"role":"model"},"finishReason":"STOP"}]}`+"\n\n")
			}
		}
	}))
	defer googleSrv.Close()

	_, _ = handler.store.CreateProviderKey(ProviderGoogle, "G1", "AIzaFake111", 0)
	handler.pool.googleBaseURL = googleSrv.URL

	mux := http.NewServeMux()
	handler.RegisterRoutes(mux, func(fn http.HandlerFunc) http.Handler { return fn })

	// 1. step_confirm over HTTP POST /api/agent/sessions/{id}/messages prompts even for safe Search click
	sess1, _ := handler.store.CreateSession("Step Confirm HTTP", "chat", "fast")
	scenario.Store("step_confirm_safe_click")
	llmStep.Store(0)
	actExecuted.Store(0)

	subCh, unsub := handler.orchestrator.Subscribe(sess1.ID)
	defer unsub()
	go func() {
		for ev := range subCh {
			if ev.Type == "confirmation_required" {
				if req, ok := ev.Data.(ConfirmationRequest); ok {
					_ = handler.registry.ResolveConfirmation(req.ApprovalID, true, nil)
					return
				}
			}
		}
	}()

	reqBody := bytes.NewBufferString(`{"content":"klik search","tier":"fast","desktopMode":"step_confirm"}`)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/agent/sessions/"+sess1.ID+"/messages", reqBody))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Clicked Search after step confirm.") {
		t.Fatalf("expected step_confirm SSE turn success, code=%d body=%s", rec.Code, rec.Body.String())
	}
	if actExecuted.Load() != 1 {
		t.Fatalf("expected 1 executed desktop_act after approval, got %d", actExecuted.Load())
	}

	// 2. auto_safe rejects risky click on e5 ("Send") -> tool never executes, no flow saved
	sess2, _ := handler.store.CreateSession("Reject Risky", "chat", "fast")
	scenario.Store("auto_safe_reject_send")
	llmStep.Store(0)
	actExecuted.Store(0)
	var sawConfirm bool
	_, err = handler.orchestrator.RunChatTurn(context.Background(), sess2.ID, "klik send", "fast", nil, DesktopModeAutoSafe, func(ev StreamEvent) {
		if ev.Type == "confirmation_required" {
			sawConfirm = true
			if req, ok := ev.Data.(ConfirmationRequest); ok {
				go func() {
					_ = handler.registry.ResolveConfirmation(req.ApprovalID, false, nil)
				}()
			}
		}
	})
	if err != nil {
		t.Fatalf("auto_safe_reject_send failed: %v", err)
	}
	if !sawConfirm || actExecuted.Load() != 0 {
		t.Fatalf("expected risky Send click confirmation (%v) and 0 executions on reject (got %d)", sawConfirm, actExecuted.Load())
	}
	flows2, _ := handler.store.ListDesktopFlows(10)
	if len(flows2) != 0 {
		t.Fatalf("expected no flow saved after user rejection, got %d", len(flows2))
	}

	// 3. Desktop turn allows >12 steps (14 steps succeed within 20-step budget)
	sess3, _ := handler.store.CreateSession("14 Steps", "chat", "fast")
	scenario.Store("desktop_14_steps")
	llmStep.Store(0)
	actExecuted.Store(0)
	msg3, err := handler.orchestrator.RunChatTurn(context.Background(), sess3.ID, "do 14 clicks", "fast", nil, DesktopModeAutoSafe, func(StreamEvent) {})
	if err != nil {
		t.Fatalf("desktop_14_steps failed: %v", err)
	}
	if actExecuted.Load() != 14 || msg3.Content != "Completed 14 desktop steps." {
		t.Fatalf("expected 14 executed steps and completion, got acts=%d content=%q", actExecuted.Load(), msg3.Content)
	}
}

func TestApproveRiskyBypassBlockedAndLargeObserveSnapshotOptionAConfirm(t *testing.T) {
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

	// Build a >5000-char desktop_observe_ui response with 60 elements, putting "Send" at e55.
	elems := make([]ObservedUIElement, 0, 60)
	for i := 1; i <= 60; i++ {
		lbl := fmt.Sprintf("Conversation item number %d with extra preview text", i)
		if i == 55 {
			lbl = "Send"
		}
		elems = append(elems, ObservedUIElement{
			Ref:        fmt.Sprintf("e%d", i),
			Role:       "AXButton",
			Label:      lbl,
			BoundsNorm: &NormBounds{X: 0.75, Y: 0.88, W: 0.09, H: 0.05},
		})
	}
	bigObsBytes, _ := json.Marshal(map[string]any{
		"ok":                true,
		"snapshotId":        "snap_big",
		"frontmostApp":      "WhatsApp",
		"frontmostBundleId": "net.whatsapp.WhatsApp",
		"elements":          elems,
	})
	if len(bigObsBytes) <= 5000 {
		t.Fatalf("expected >5000 char observe payload, got %d", len(bigObsBytes))
	}

	var firstFlowApproveRisky atomic.Bool
	var flowCalls atomic.Int32
	var sendActCalls atomic.Int32

	cleanupMac := connectFakeMacAgent(t, hub, "secret", true, true, []agenthub.RemoteToolSpec{
		{Name: "desktop_observe_ui", Description: "Observe"},
		{Name: "desktop_act", Description: "Act"},
		{Name: "desktop_run_flow", Description: "Run flow"},
	}, func(name string, raw json.RawMessage) (string, error) {
		switch name {
		case "desktop_observe_ui":
			return string(bigObsBytes), nil
		case "desktop_act":
			sendActCalls.Add(1)
			return `{"ok":true,"action":"click","screenChanged":true,"pausedByUser":false}`, nil
		case "desktop_run_flow":
			var req struct {
				ApproveRisky bool `json:"approve_risky"`
			}
			_ = json.Unmarshal(raw, &req)
			if flowCalls.Add(1) == 1 {
				firstFlowApproveRisky.Store(req.ApproveRisky)
				return `{"ok":true,"status":"confirm_risky","completedSteps":1,"pendingStepIndex":1,"pendingStepSummary":"Click Send","targetBoundsNorm":{"x":0.75,"y":0.88,"w":0.09,"h":0.05},"targetLabel":"Send"}`, nil
			}
			return `{"ok":true,"status":"completed","completedSteps":2}`, nil
		default:
			return `{"ok":true}`, nil
		}
	})
	defer cleanupMac()

	var scenario atomic.Value
	var llmStep atomic.Int32
	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "embedContent") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"embedding":{"values":[0.1,0.2,0.3]}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		n := llmStep.Add(1)
		switch scenario.Load().(string) {
		case "llm_approve_bypass":
			if n == 1 {
				// LLM maliciously/erroneously passes approve_risky: true directly
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_run_flow","args":{"approve_risky":true,"steps":[{"action":"click","locator":{"label":"Send"},"risky":true}]}}}]}}]}`+"\n\n")
				return
			}
			_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"text":"Done."}],"role":"model"},"finishReason":"STOP"}]}`+"\n\n")
		case "large_observe_ref_send":
			switch n {
			case 1:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_observe_ui","args":{}}}]}}]}`+"\n\n")
			case 2:
				// Ref-only click without explicit label in args; relies on e55 from >5000-char observe output
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"desktop_act","args":{"action":"click","ref":"e55"}}}]}}]}`+"\n\n")
			default:
				_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"parts":[{"text":"Rejected."}],"role":"model"},"finishReason":"STOP"}]}`+"\n\n")
			}
		}
	}))
	defer googleSrv.Close()

	_, _ = handler.store.CreateProviderKey(ProviderGoogle, "G1", "AIzaFake111", 0)
	handler.pool.googleBaseURL = googleSrv.URL

	// 1. Prove LLM-supplied approve_risky:true is stripped/forced false in step_confirm and auto_safe
	sess1, _ := handler.store.CreateSession("Bypass Check", "chat", "fast")
	scenario.Store("llm_approve_bypass")
	llmStep.Store(0)
	var confirmCount atomic.Int32
	_, err = handler.orchestrator.RunChatTurn(context.Background(), sess1.ID, "run risky flow", "fast", nil, DesktopModeStepConfirm, func(ev StreamEvent) {
		if ev.Type == "confirmation_required" {
			confirmCount.Add(1)
			if req, ok := ev.Data.(ConfirmationRequest); ok {
				go func() {
					_ = handler.registry.ResolveConfirmation(req.ApprovalID, true, nil)
				}()
			}
		}
	})
	if err != nil {
		t.Fatalf("llm_approve_bypass failed: %v", err)
	}
	if firstFlowApproveRisky.Load() {
		t.Fatalf("expected server to force approve_risky=false on initial desktop_run_flow call")
	}
	if confirmCount.Load() < 2 {
		t.Fatalf("expected both step_confirm pre-flow confirm AND confirm_risky pause confirm, got %d", confirmCount.Load())
	}

	// 2. Prove >5000-char desktop_observe_ui populates lastElementsByRef so ref-only click on e55 ("Send") triggers Option-A confirmation
	sess2, _ := handler.store.CreateSession("Big Snapshot Ref Risk", "chat", "fast")
	scenario.Store("large_observe_ref_send")
	llmStep.Store(0)
	var sawConfirmForSend bool
	var sawHighlightBounds bool
	_, err = handler.orchestrator.RunChatTurn(context.Background(), sess2.ID, "click e55", "fast", nil, DesktopModeAutoSafe, func(ev StreamEvent) {
		if ev.Type == "desktop_target" {
			if dt, ok := ev.Data.(DesktopTargetEvent); ok && dt.Phase == "confirm_pending" && dt.BoundsNorm != nil && dt.Label == "Send" {
				sawHighlightBounds = true
			}
		}
		if ev.Type == "confirmation_required" {
			if req, ok := ev.Data.(ConfirmationRequest); ok && strings.Contains(req.Summary, "Send") {
				sawConfirmForSend = true
				go func() {
					_ = handler.registry.ResolveConfirmation(req.ApprovalID, false, nil)
				}()
			}
		}
	})
	if err != nil {
		t.Fatalf("large_observe_ref_send failed: %v", err)
	}
	if !sawConfirmForSend || !sawHighlightBounds || sendActCalls.Load() != 0 {
		t.Fatalf("expected Option-A confirmation (%v) + bounds highlight (%v) and 0 executions on reject (got %d)",
			sawConfirmForSend, sawHighlightBounds, sendActCalls.Load())
	}
}

func TestFlowDistillationGeneralizesDirectClickedContact(t *testing.T) {
	trace := []desktopTraceStep{
		{
			Step:        DesktopFlowStep{Action: "open_app", App: "\u200eWhatsApp"},
			AppName:     "\u200eWhatsApp",
			AppBundleID: "net.whatsapp.WhatsApp",
		},
		{
			Step: DesktopFlowStep{
				Action: "click",
				Locator: &SemanticLocator{
					AppBundleID: "net.whatsapp.WhatsApp",
					Role:        "AXButton",
					Label:       "Juan Comsci B29",
					ZoneHint:    &NormPoint{X: 0.3045, Y: 0.5419},
				},
			},
			AppName:     "\u200eWhatsApp",
			AppBundleID: "net.whatsapp.WhatsApp",
			RawLabel:    "Juan Comsci B29",
		},
		{
			Step: DesktopFlowStep{
				Action: "type",
				Locator: &SemanticLocator{
					AppBundleID: "net.whatsapp.WhatsApp",
					Role:        "AXTextArea",
					Identifier:  "ChatBar_ComposerTextView",
					Label:       "\u200eCompose message",
					ZoneHint:    &NormPoint{X: 0.6658, Y: 0.7894},
				},
				TextTemplate: "test doang ini, pesaing deskdive men",
			},
			AppName:     "\u200eWhatsApp",
			AppBundleID: "net.whatsapp.WhatsApp",
			RawText:     "test doang ini, pesaing deskdive men",
		},
		{
			Step:        DesktopFlowStep{Action: "key", Chord: []string{"Return"}, Risky: true},
			AppName:     "\u200eWhatsApp",
			AppBundleID: "net.whatsapp.WhatsApp",
		},
	}

	flow := buildDeterministicFlow(`kirim pesan whatsapp ke juan: "test doang ini, pesaing deskdive men"`, trace)

	if flow.AppName != "WhatsApp" {
		t.Fatalf("expected clean AppName 'WhatsApp' without LRM mark, got %q", flow.AppName)
	}
	if strings.Contains(strings.ToLower(flow.Name), "juan") || strings.Contains(strings.ToLower(flow.Description), "juan") {
		t.Fatalf("expected generic flow name/description without hardcoded contact, got name=%q desc=%q", flow.Name, flow.Description)
	}
	if len(flow.Params) != 2 || flow.Params[0] != "contact" || flow.Params[1] != "message" {
		t.Fatalf("expected params [contact message], got %v", flow.Params)
	}
	clickLoc := flow.Steps[1].Locator
	if clickLoc == nil || clickLoc.TextContains != "{{contact}}" || clickLoc.Label != "" || clickLoc.ZoneHint != nil {
		t.Fatalf("expected generalized click locator with textContains={{contact}} and cleared label/zoneHint, got %+v", clickLoc)
	}
	if flow.Steps[2].TextTemplate != "{{message}}" {
		t.Fatalf("expected message step textTemplate={{message}}, got %q", flow.Steps[2].TextTemplate)
	}
	if !flow.Steps[3].Risky {
		t.Fatalf("expected final Return step to stay risky=true")
	}
}

func TestFlowDistillationActiveChatMessageNotContact(t *testing.T) {
	trace := []desktopTraceStep{
		{
			Step: DesktopFlowStep{
				Action:       "type",
				App:          "WhatsApp",
				TextTemplate: "halo semua, ini test dari opsdeck",
			},
			AppName:     "WhatsApp",
			AppBundleID: "net.whatsapp.WhatsApp",
			RawText:     "halo semua, ini test dari opsdeck",
		},
		{
			Step: DesktopFlowStep{
				Action: "key",
				Chord:  []string{"Return"},
				Risky:  true,
			},
			AppName:     "WhatsApp",
			AppBundleID: "net.whatsapp.WhatsApp",
		},
	}

	flow := buildDeterministicFlow("kirim pesan ini", trace)
	if len(flow.Params) != 1 || flow.Params[0] != "message" {
		t.Fatalf("expected params [message], got %v", flow.Params)
	}
	if flow.Steps[0].TextTemplate != "{{message}}" {
		t.Fatalf("expected first step textTemplate={{message}}, got %q", flow.Steps[0].TextTemplate)
	}
	if flow.Name != "Kirim Pesan WhatsApp (Chat Aktif)" {
		t.Fatalf("unexpected active-chat flow name: %q", flow.Name)
	}
	compact := formatFlowStepsCompact(flow.Steps)
	if !strings.Contains(compact, "type({{message}})") || !strings.Contains(compact, "key(Return)") {
		t.Fatalf("unexpected compact step outline: %q", compact)
	}
}

func TestFlowDistillationRejectsLockScreenAndClearQuery(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()
	fm := NewFlowManager(store, nil)
	ctx := context.Background()

	lockTrace := []desktopTraceStep{
		{
			Step:        DesktopFlowStep{Action: "open_app", App: "WhatsApp"},
			AppName:     "WhatsApp",
			AppBundleID: "net.whatsapp.WhatsApp",
		},
		{
			Step:        DesktopFlowStep{Action: "click", Locator: &SemanticLocator{Role: "AXButton", Label: "Some Group"}},
			AppName:     "loginwindow",
			AppBundleID: "com.apple.loginwindow",
		},
	}
	if saved, _, err := fm.DistillAndSave(ctx, "cari grup", lockTrace); err != nil || saved.ID != "" {
		t.Fatalf("expected lockscreen trace to be rejected, got saved=%+v err=%v", saved, err)
	}

	clearTrace := []desktopTraceStep{
		{
			Step:        DesktopFlowStep{Action: "type", TextTemplate: "WEC Dota"},
			AppName:     "Brave Browser",
			AppBundleID: "com.brave.Browser",
		},
		{
			Step:        DesktopFlowStep{Action: "click", Locator: &SemanticLocator{Role: "AXButton", Label: "Hapus kueri penelusuran"}},
			AppName:     "Brave Browser",
			AppBundleID: "com.brave.Browser",
		},
		{
			Step:        DesktopFlowStep{Action: "key", Chord: []string{"Return"}},
			AppName:     "Brave Browser",
			AppBundleID: "com.brave.Browser",
		},
	}
	if saved, _, err := fm.DistillAndSave(ctx, "cari youtube", clearTrace); err != nil || saved.ID != "" {
		t.Fatalf("expected clear-search trace to be rejected, got saved=%+v err=%v", saved, err)
	}
}

func TestDesktopRunFlowMissingParamsRejected(t *testing.T) {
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

	var called atomic.Int32
	cleanupMac := connectFakeMacAgent(t, hub, "secret", true, true, []agenthub.RemoteToolSpec{
		{Name: "desktop_run_flow", Description: "Run flow"},
	}, func(name string, _ json.RawMessage) (string, error) {
		called.Add(1)
		return `{"ok":true,"status":"completed"}`, nil
	})
	defer cleanupMac()

	if _, err := handler.store.UpsertDesktopFlow(DesktopFlow{
		ID:          "flow_msg_only",
		Name:        "Kirim Pesan WhatsApp (Chat Aktif)",
		AppName:     "WhatsApp",
		AppBundleID: "net.whatsapp.WhatsApp",
		Params:      []string{"message"},
		Steps: []DesktopFlowStep{
			{Action: "type", App: "WhatsApp", TextTemplate: "{{message}}"},
			{Action: "key", Chord: []string{"Return"}, Risky: true},
		},
	}, nil); err != nil {
		t.Fatalf("UpsertDesktopFlow failed: %v", err)
	}

	dState := newDesktopTurnState(DesktopModeAutoSafe)
	tc := ToolCallRecord{
		ID:   "call_1",
		Name: "desktop_run_flow",
		Args: json.RawMessage(`{"flow_id":"flow_msg_only","params":{"contact":"jajaran orang berusaha"}}`),
	}
	out, status, _, _, _ := handler.orchestrator.executeToolWithDesktopGuards(
		context.Background(), "s1", tc, dState, func(StreamEvent) {}, func(StreamEvent) {},
	)
	if status != "error" || !strings.Contains(out, "missing [message]") {
		t.Fatalf("expected missing param error mentioning [message], got status=%q out=%s", status, out)
	}
	if called.Load() != 0 {
		t.Fatalf("expected remote desktop_run_flow not to be invoked, got %d calls", called.Load())
	}
}

func TestDesktopActAuthoritativeScreenLocked(t *testing.T) {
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

	var nextResp atomic.Value
	cleanupMac := connectFakeMacAgent(t, hub, "secret", true, true, []agenthub.RemoteToolSpec{
		{Name: "desktop_act", Description: "Act"},
	}, func(name string, _ json.RawMessage) (string, error) {
		return nextResp.Load().(string), nil
	})
	defer cleanupMac()

	// 1. Explicit screenLocked=false overrides stale frontmostApp="loginwindow"
	nextResp.Store(`{"ok":true,"action":"click","screenChanged":true,"deltaUI":{"frontmostApp":"loginwindow","frontmostBundleId":"com.apple.loginwindow","screenLocked":false,"afterCount":12}}`)
	dState1 := newDesktopTurnState(DesktopModeAutoSafe)
	out1, st1, _, _, _ := handler.orchestrator.executeToolWithDesktopGuards(
		context.Background(), "s1", ToolCallRecord{ID: "c1", Name: "desktop_act", Args: json.RawMessage(`{"action":"click","x":0.5,"y":0.5}`)},
		dState1, func(StreamEvent) {}, func(StreamEvent) {},
	)
	if st1 != "done" || dState1.screenLocked || strings.Contains(out1, "Target workstation screen is locked") {
		t.Fatalf("expected screenLocked=false to prevent false lock warning, got status=%q locked=%v out=%s", st1, dState1.screenLocked, out1)
	}

	// 2. Explicit screenLocked=true marks state locked and injects warning
	nextResp.Store(`{"ok":true,"action":"click","screenChanged":false,"deltaUI":{"frontmostApp":"loginwindow","frontmostBundleId":"com.apple.loginwindow","screenLocked":true,"afterCount":0}}`)
	dState2 := newDesktopTurnState(DesktopModeAutoSafe)
	out2, st2, _, _, _ := handler.orchestrator.executeToolWithDesktopGuards(
		context.Background(), "s2", ToolCallRecord{ID: "c2", Name: "desktop_act", Args: json.RawMessage(`{"action":"click","x":0.5,"y":0.5}`)},
		dState2, func(StreamEvent) {}, func(StreamEvent) {},
	)
	if st2 != "done" || !dState2.screenLocked || !strings.Contains(out2, "Target workstation screen is locked") {
		t.Fatalf("expected screenLocked=true to mark locked and inject warning, got status=%q locked=%v out=%s", st2, dState2.screenLocked, out2)
	}
}



