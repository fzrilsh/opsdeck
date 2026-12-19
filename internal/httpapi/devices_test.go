package httpapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"opsdeck/internal/agenthub"
	"opsdeck/internal/auth"
	"opsdeck/internal/cache"
	"opsdeck/internal/config"
	"opsdeck/internal/devices"
	"opsdeck/internal/domain"
	"opsdeck/internal/prbot"
)

func loginTestServer(t *testing.T, handler http.Handler, pin string) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(`{"pin":"`+pin+`"}`))
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.CookieName {
			return c
		}
	}
	t.Fatal("missing session cookie")
	return nil
}

func TestDeviceLifecycleEnrollmentInstallersAndIntegrations(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	agentBinDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(agentBinDir, "opsdeck-agent-linux-amd64"), []byte("ELF-MOCK-AGENT"), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := config.ServerConfig{
		DataDir:        dataDir,
		AgentBinDir:    agentBinDir,
		HubDeviceID:    "neolite",
		HubDeviceLabel: "neolite",
		AgentSecret:    "legacy-sec",
		PublicBaseURL:  "https://opsdeck.example.com",
	}
	authMgr := auth.NewManagerWithDataDir("123456", "sess-sec", dataDir)
	hub := agenthub.NewHub("legacy-sec")
	devStore := devices.NewStore(nil)
	if err := devStore.EnsureSeedDevices(ctx, cfg.HubDeviceID, cfg.HubDeviceLabel, true); err != nil {
		t.Fatal(err)
	}
	hub.SetDeviceStore(devStore)
	prClient := prbot.NewClient("", "", "", dataDir)

	srv := NewServer(cfg, cache.New(), authMgr, hub, nil, nil, prClient, nil, nil, nil)
	srv.SetDeviceStore(devStore, nil)
	handler := srv.Routes()
	cookie := loginTestServer(t, handler, "123456")

	// 1. POST /api/devices creates device + 15m enrollment token + install snippets.
	createReq := httptest.NewRequest(http.MethodPost, "/api/devices", bytes.NewBufferString(`{"id":"win-pc","name":"Workstation Win","kind":"workstation","os":"windows","diskThresholdGb":12}`))
	createReq.AddCookie(cookie)
	createRec := httptest.NewRecorder()
	handler.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 create device, got %d: %s", createRec.Code, createRec.Body.String())
	}
	var createRes struct {
		Device          domain.ManagedDevice `json:"device"`
		EnrollmentToken string               `json:"enrollmentToken"`
		Install         map[string]string    `json:"install"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &createRes); err != nil {
		t.Fatal(err)
	}
	if createRes.Device.ID != "win-pc" || createRes.EnrollmentToken == "" || !strings.Contains(createRes.Install["windowsPowershell"], createRes.EnrollmentToken) {
		t.Fatalf("unexpected create device response: %+v", createRes)
	}

	// 2. Unauthenticated installer scripts & binary download validate token without consuming it.
	winReq := httptest.NewRequest(http.MethodGet, "/install/win?token="+createRes.EnrollmentToken+"&vnc=1", nil)
	winRec := httptest.NewRecorder()
	handler.ServeHTTP(winRec, winReq)
	if winRec.Code != http.StatusOK || !strings.Contains(winRec.Body.String(), "GlavSoft.TightVNC") || !strings.Contains(winRec.Body.String(), "OpsDeckAgent") {
		t.Fatalf("unexpected /install/win response (%d): %s", winRec.Code, winRec.Body.String())
	}

	unixReq := httptest.NewRequest(http.MethodGet, "/install/unix?token="+createRes.EnrollmentToken, nil)
	unixRec := httptest.NewRecorder()
	handler.ServeHTTP(unixRec, unixReq)
	if unixRec.Code != http.StatusOK || !strings.Contains(unixRec.Body.String(), "opsdeck-agent.service") {
		t.Fatalf("unexpected /install/unix response (%d): %s", unixRec.Code, unixRec.Body.String())
	}

	dlReq := httptest.NewRequest(http.MethodGet, "/downloads/agent/linux/amd64?token="+createRes.EnrollmentToken, nil)
	dlRec := httptest.NewRecorder()
	handler.ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusOK || dlRec.Body.String() != "ELF-MOCK-AGENT" {
		t.Fatalf("unexpected binary download (%d): %q", dlRec.Code, dlRec.Body.String())
	}

	// 3. POST /api/enroll/exchange consumes single-use enrollment token and returns persistent token.
	exBody, _ := json.Marshal(map[string]string{
		"token":    createRes.EnrollmentToken,
		"os":       "windows",
		"arch":     "amd64",
		"hostname": "WIN-WORKSTATION",
	})
	exRec := httptest.NewRecorder()
	handler.ServeHTTP(exRec, httptest.NewRequest(http.MethodPost, "/api/enroll/exchange", bytes.NewReader(exBody)))
	if exRec.Code != http.StatusOK {
		t.Fatalf("expected 200 exchange, got %d: %s", exRec.Code, exRec.Body.String())
	}
	var exRes struct {
		HubWSURL string `json:"hubWsUrl"`
		DeviceID string `json:"deviceId"`
		Token    string `json:"token"`
		Label    string `json:"label"`
		Kind     string `json:"kind"`
	}
	if err := json.Unmarshal(exRec.Body.Bytes(), &exRes); err != nil {
		t.Fatal(err)
	}
	if exRes.HubWSURL != "wss://opsdeck.example.com/api/agent/ws" || exRes.DeviceID != "win-pc" || exRes.Token == "" {
		t.Fatalf("unexpected exchange payload: %+v", exRes)
	}

	// Reusing the same enrollment token must fail.
	exRec2 := httptest.NewRecorder()
	handler.ServeHTTP(exRec2, httptest.NewRequest(http.MethodPost, "/api/enroll/exchange", bytes.NewReader(exBody)))
	if exRec2.Code != http.StatusConflict {
		t.Fatalf("expected 409 on reused enrollment token, got %d", exRec2.Code)
	}
	dlRec2 := httptest.NewRecorder()
	handler.ServeHTTP(dlRec2, httptest.NewRequest(http.MethodGet, "/downloads/agent/linux/amd64?token="+createRes.EnrollmentToken, nil))
	if dlRec2.Code == http.StatusOK {
		t.Fatalf("expected consumed token rejected on download, got 200")
	}

	// 4. PATCH /api/devices/{id}, GET /api/devices/{id}, Rotate/Revoke, DELETE local hub blocked.
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/devices/win-pc", bytes.NewBufferString(`{"name":"Studio PC","alertOffline":true,"tags":["gpu"]}`))
	patchReq.AddCookie(cookie)
	patchRec := httptest.NewRecorder()
	handler.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK || !strings.Contains(patchRec.Body.String(), `"Studio PC"`) {
		t.Fatalf("unexpected PATCH device response (%d): %s", patchRec.Code, patchRec.Body.String())
	}

	getReq := httptest.NewRequest(http.MethodGet, "/api/devices/win-pc", nil)
	getReq.AddCookie(cookie)
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), `"hasDeviceToken":true`) {
		t.Fatalf("unexpected GET /api/devices/win-pc (%d): %s", getRec.Code, getRec.Body.String())
	}

	delHubReq := httptest.NewRequest(http.MethodDelete, "/api/devices/neolite", nil)
	delHubReq.AddCookie(cookie)
	delHubRec := httptest.NewRecorder()
	handler.ServeHTTP(delHubRec, delHubReq)
	if delHubRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting local hub, got %d", delHubRec.Code)
	}

	// 5. Dynamic PR Bot integration config endpoints + overview gating.
	prGetReq := httptest.NewRequest(http.MethodGet, "/api/integrations/pr-automation", nil)
	prGetReq.AddCookie(cookie)
	prGetRec := httptest.NewRecorder()
	handler.ServeHTTP(prGetRec, prGetReq)
	if prGetRec.Code != http.StatusOK || !strings.Contains(prGetRec.Body.String(), `"enabled":false`) {
		t.Fatalf("unexpected GET /api/integrations/pr-automation (%d): %s", prGetRec.Code, prGetRec.Body.String())
	}

	badPutReq := httptest.NewRequest(http.MethodPut, "/api/integrations/pr-automation", bytes.NewBufferString(`{"enabled":true,"baseUrl":"ftp://bad"}`))
	badPutReq.AddCookie(cookie)
	badPutRec := httptest.NewRecorder()
	handler.ServeHTTP(badPutRec, badPutReq)
	if badPutRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid PR Bot URL, got %d", badPutRec.Code)
	}

	okPutReq := httptest.NewRequest(http.MethodPut, "/api/integrations/pr-automation", bytes.NewBufferString(`{"enabled":true,"baseUrl":"http://127.0.0.1:9999"}`))
	okPutReq.AddCookie(cookie)
	okPutRec := httptest.NewRecorder()
	handler.ServeHTTP(okPutRec, okPutReq)
	if okPutRec.Code != http.StatusOK || !strings.Contains(okPutRec.Body.String(), `"enabled":true`) {
		t.Fatalf("expected 200 PUT /api/integrations/pr-automation, got %d: %s", okPutRec.Code, okPutRec.Body.String())
	}

	ovReq := httptest.NewRequest(http.MethodGet, "/api/overview", nil)
	ovReq.AddCookie(cookie)
	ovRec := httptest.NewRecorder()
	handler.ServeHTTP(ovRec, ovReq)
	if ovRec.Code != http.StatusOK {
		t.Fatalf("expected 200 /api/overview, got %d", ovRec.Code)
	}
	var ov domain.OverviewPayload
	if err := json.Unmarshal(ovRec.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if ov.HubDeviceID != "neolite" || len(ov.Devices) < 3 || !ov.PrAutomation.Enabled {
		t.Fatalf("unexpected overview payload: hub=%q devices=%d prEnabled=%v", ov.HubDeviceID, len(ov.Devices), ov.PrAutomation.Enabled)
	}

	// Revoke token and delete win-pc cleanly.
	revReq := httptest.NewRequest(http.MethodPost, "/api/devices/win-pc/revoke-token", nil)
	revReq.AddCookie(cookie)
	revRec := httptest.NewRecorder()
	handler.ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusOK || !strings.Contains(revRec.Body.String(), `"hasDeviceToken":false`) {
		t.Fatalf("unexpected revoke response (%d): %s", revRec.Code, revRec.Body.String())
	}

	delReq := httptest.NewRequest(http.MethodDelete, "/api/devices/win-pc", nil)
	delReq.AddCookie(cookie)
	delRec := httptest.NewRecorder()
	handler.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("expected 200 delete win-pc, got %d: %s", delRec.Code, delRec.Body.String())
	}
}

func TestDevicePTYTerminalAndVNCRoundtrip(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	authMgr := auth.NewManagerWithDataDir("123456", "sess-sec", dataDir)
	hub := agenthub.NewHub("test-sec")
	devStore := devices.NewStore(nil)
	_ = devStore.EnsureSeedDevices(ctx, "neolite", "neolite", true)
	_, _ = devStore.CreateDevice(ctx, devices.CreateDeviceInput{
		ID:   "win-box",
		Name: "Windows Box",
		Kind: devices.KindWorkstation,
	})
	en, _ := devStore.CreateEnrollmentToken(ctx, "win-box", time.Minute)
	ex, _ := devStore.ExchangeEnrollmentToken(ctx, en.Token)
	hub.SetDeviceStore(devStore)

	srv := NewServer(config.ServerConfig{DataDir: dataDir, HubDeviceID: "neolite"}, cache.New(), authMgr, hub, nil, nil, nil, nil, nil, nil)
	srv.SetDeviceStore(devStore, nil)
	httpSrv := httptest.NewServer(srv.Routes())
	defer httpSrv.Close()

	// Connect mock win-box WS agent
	wsURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/api/agent/ws?deviceId=win-box"
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+ex.Token)
	agentConn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatal(err)
	}
	defer agentConn.Close()

	_ = agentConn.WriteJSON(map[string]any{
		"type":         "register_tools",
		"deviceId":     "win-box",
		"os":           "windows",
		"arch":         "amd64",
		"vncAvailable": true,
		"capabilities": []string{"telemetry", "terminal", "vnc"},
		"tools":        []any{},
	})

	go func() {
		for {
			mt, raw, rerr := agentConn.ReadMessage()
			if rerr != nil {
				return
			}
			if mt == websocket.BinaryMessage && len(raw) >= 18 {
				sid := strings.TrimRight(string(raw[:16]), "\x00 ")
				flags := binary.BigEndian.Uint16(raw[16:18])
				frame := make([]byte, 18+len(raw)-18+5)
				copy(frame[:16], sid)
				binary.BigEndian.PutUint16(frame[16:18], flags)
				if (flags & agenthub.FrameFlagPTYData) != 0 {
					copy(frame[18:], append([]byte("PTY:"), raw[18:]...))
				} else {
					copy(frame[18:], append([]byte("VNC:"), raw[18:]...))
				}
				_ = agentConn.WriteMessage(websocket.BinaryMessage, frame[:18+4+len(raw)-18])
				continue
			}
			var ctrl struct {
				Type     string `json:"type"`
				StreamID string `json:"streamId"`
				Cols     int    `json:"cols"`
				Rows     int    `json:"rows"`
			}
			if json.Unmarshal(raw, &ctrl) == nil {
				switch ctrl.Type {
				case "pty_open":
					_ = agentConn.WriteJSON(map[string]any{"type": "pty_ready", "streamId": ctrl.StreamID, "shell": "pwsh.exe", "cols": ctrl.Cols, "rows": ctrl.Rows})
				case "vnc_open":
					_ = agentConn.WriteJSON(map[string]any{"type": "vnc_ready", "streamId": ctrl.StreamID})
				}
			}
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, vnc := hub.VNCStatusForDevice("win-box"); vnc {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	cookie := loginTestServer(t, httpSrv.Config.Handler, "123456")
	wsHdr := http.Header{}
	wsHdr.Set("Cookie", cookie.String())

	// Terminal PTY WS bridge test
	termURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/ws/devices/win-box/terminal?cols=90&rows=30"
	termConn, _, err := websocket.DefaultDialer.Dial(termURL, wsHdr)
	if err != nil {
		t.Fatalf("dial device terminal ws failed: %v", err)
	}
	defer termConn.Close()
	_ = termConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, readyRaw, err := termConn.ReadMessage()
	if err != nil || !strings.Contains(string(readyRaw), `"pwsh.exe"`) {
		t.Fatalf("expected pty ready JSON, got %q err=%v", string(readyRaw), err)
	}
	_ = termConn.WriteJSON(map[string]any{"type": "input", "data": "dir\r"})
	mt, outRaw, err := termConn.ReadMessage()
	if err != nil || mt != websocket.BinaryMessage || string(outRaw) != "PTY:dir\r" {
		t.Fatalf("expected PTY:dir\\r, got mt=%d body=%q err=%v", mt, string(outRaw), err)
	}

	// Non-Mac VNC WS bridge test
	vncDialer := websocket.Dialer{Subprotocols: []string{"binary"}}
	vncURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/ws/devices/win-box/vnc"
	vncConn, _, err := vncDialer.Dial(vncURL, wsHdr)
	if err != nil {
		t.Fatalf("dial device vnc ws failed: %v", err)
	}
	defer vncConn.Close()
	_ = vncConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_ = vncConn.WriteMessage(websocket.BinaryMessage, []byte("RFB"))
	mt2, vncOut, err := vncConn.ReadMessage()
	if err != nil || mt2 != websocket.BinaryMessage || string(vncOut) != "VNC:RFB" {
		t.Fatalf("expected VNC:RFB, got mt=%d body=%q err=%v", mt2, string(vncOut), err)
	}

	// Verify VNC status exposes both "available" and "vncAvailable".
	vncStReq := httptest.NewRequest(http.MethodGet, "/api/devices/win-box/vnc/status", nil)
	vncStReq.AddCookie(cookie)
	vncStRec := httptest.NewRecorder()
	httpSrv.Config.Handler.ServeHTTP(vncStRec, vncStReq)
	if vncStRec.Code != http.StatusOK || !strings.Contains(vncStRec.Body.String(), `"available":true`) || !strings.Contains(vncStRec.Body.String(), `"vncAvailable":true`) {
		t.Fatalf("unexpected VNC status JSON (%d): %s", vncStRec.Code, vncStRec.Body.String())
	}

	// Verify local hub terminal status exposes transport=ssh and os=linux.
	hubTermReq := httptest.NewRequest(http.MethodGet, "/api/devices/neolite/terminal/status", nil)
	hubTermReq.AddCookie(cookie)
	hubTermRec := httptest.NewRecorder()
	httpSrv.Config.Handler.ServeHTTP(hubTermRec, hubTermReq)
	if hubTermRec.Code != http.StatusOK || !strings.Contains(hubTermRec.Body.String(), `"transport":"ssh"`) || !strings.Contains(hubTermRec.Body.String(), `"os":"linux"`) {
		t.Fatalf("unexpected hub terminal status JSON (%d): %s", hubTermRec.Code, hubTermRec.Body.String())
	}
}

func TestRequestBaseURLRejectsScriptInjectionHosts(t *testing.T) {
	srv := &Server{}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8000/install/win", nil)
	req.Host = "evil.com';calc.exe;'"
	req.Header.Set("X-Forwarded-Host", "bad.local'\nid")
	if got := srv.requestBaseURL(req); got != "http://localhost:8000" {
		t.Fatalf("expected fallback to http://localhost:8000 for malicious hosts, got %q", got)
	}
	req2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8000/install/win", nil)
	req2.Header.Set("X-Forwarded-Proto", "https")
	req2.Header.Set("X-Forwarded-Host", "opsdeck.example.com:8443")
	if got := srv.requestBaseURL(req2); got != "https://opsdeck.example.com:8443" {
		t.Fatalf("expected clean forwarded origin, got %q", got)
	}
}
