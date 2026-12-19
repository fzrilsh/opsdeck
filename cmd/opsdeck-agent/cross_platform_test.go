package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestStreamBinaryFrameRoundtrip(t *testing.T) {
	payload := []byte("ls -la\r\n")
	frame := encodeStreamBinaryFrame("pty-1234", FrameFlagPTYData, payload)
	if len(frame) != 18+len(payload) {
		t.Fatalf("expected frame len %d, got %d", 18+len(payload), len(frame))
	}
	sid, flags, gotPayload, ok := decodeStreamBinaryFrame(frame)
	if !ok {
		t.Fatalf("expected valid decode")
	}
	if sid != "pty-1234" {
		t.Fatalf("expected streamId pty-1234, got %q", sid)
	}
	if flags != FrameFlagPTYData {
		t.Fatalf("expected flags=0x%04x, got 0x%04x", FrameFlagPTYData, flags)
	}
	if string(gotPayload) != string(payload) {
		t.Fatalf("expected payload %q, got %q", payload, gotPayload)
	}
}

func TestEnrollmentAndPersistentConfigLifecycle(t *testing.T) {
	var seenReq map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/enroll/exchange" {
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&seenReq); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"hubWsUrl": "wss://opsdeck.example.com/api/agent/ws",
			"deviceId": "win-lab-01",
			"token":    "tok-secret-999",
			"label":    "Lab Windows PC",
			"kind":     "workstation",
		})
	}))
	defer srv.Close()

	cfgPath := filepath.Join(t.TempDir(), "opsdeck-agent", "config.json")
	opts := cliOptions{
		EnrollURL:  srv.URL,
		Token:      "enroll-123",
		ConfigPath: cfgPath,
	}

	pc, savedPath, err := runEnrollment(context.Background(), opts)
	if err != nil {
		t.Fatalf("runEnrollment failed: %v", err)
	}
	if savedPath != cfgPath {
		t.Fatalf("expected savedPath %s, got %s", cfgPath, savedPath)
	}
	if seenReq["token"] != "enroll-123" || seenReq["os"] != runtime.GOOS || seenReq["arch"] != runtime.GOARCH {
		t.Fatalf("unexpected enrollment request body: %+v", seenReq)
	}
	if pc.DeviceID != "win-lab-01" || pc.Token != "tok-secret-999" || pc.Kind != "workstation" {
		t.Fatalf("unexpected persistent config: %+v", pc)
	}

	if runtime.GOOS != "windows" {
		st, err := os.Stat(cfgPath)
		if err != nil {
			t.Fatalf("stat config: %v", err)
		}
		if perm := st.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected mode 0600, got %o", perm)
		}
	}

	rt, err := loadRuntimeConfig(cliOptions{ConfigPath: cfgPath})
	if err != nil {
		t.Fatalf("loadRuntimeConfig failed: %v", err)
	}
	if rt.HubWSURL != "wss://opsdeck.example.com/api/agent/ws" ||
		rt.AgentSecret != "tok-secret-999" ||
		rt.DeviceID != "win-lab-01" ||
		rt.Label != "Lab Windows PC" ||
		rt.Kind != "workstation" {
		t.Fatalf("unexpected runtime config: %+v", rt)
	}

	wsURL := buildWSURLWithDeviceID(rt.HubWSURL, rt.DeviceID)
	if !strings.Contains(wsURL, "deviceId=win-lab-01") {
		t.Fatalf("expected deviceId query param in %s", wsURL)
	}
}

func TestEnvFallbackPreservesMacAndAgentSecret(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("OPSDECK_AGENT_SECRET", "")
	t.Setenv("AGENT_SECRET", "env-secret-abc")
	t.Setenv("OPSDECK_HUB_WS_URL", "wss://hub.test/api/agent/ws")
	t.Setenv("OPSDECK_DEVICE_ID", "custom-dev")

	rt, err := loadRuntimeConfig(cliOptions{})
	if err != nil {
		t.Fatalf("loadRuntimeConfig failed: %v", err)
	}
	if rt.AgentSecret != "env-secret-abc" || rt.HubWSURL != "wss://hub.test/api/agent/ws" || rt.DeviceID != "custom-dev" {
		t.Fatalf("unexpected env fallback runtime config: %+v", rt)
	}
}

func TestUniversalToolAliasesExposedAndRunShell(t *testing.T) {
	runner := newLocalToolRunner(nil)
	specs := runner.toolSpecs()
	byName := make(map[string]bool, len(specs))
	for _, s := range specs {
		byName[s.Name] = true
	}
	for _, required := range []string{"run_shell", "get_storage_breakdown"} {
		if !byName[required] {
			t.Fatalf("expected universal tool %q in toolSpecs, got keys=%v", required, byName)
		}
	}
	if runtime.GOOS == "darwin" {
		for _, macTool := range []string{"mac_run_shell", "mac_open_app_or_url", "mac_take_screenshot", "open_app_or_url", "take_screenshot"} {
			if !byName[macTool] {
				t.Fatalf("expected macOS tool %q in toolSpecs", macTool)
			}
		}
	}

	out, err := runner.Execute(context.Background(), "run_shell", json.RawMessage(`{"command":"echo UNIVERSAL_SHELL_OK"}`))
	if err != nil {
		t.Fatalf("run_shell failed: %v", err)
	}
	if !strings.Contains(out, "UNIVERSAL_SHELL_OK") {
		t.Fatalf("unexpected run_shell output: %q", out)
	}
}
