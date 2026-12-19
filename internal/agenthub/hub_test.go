package agenthub

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"opsdeck/internal/devices"
	"opsdeck/internal/domain"
)

func dialTestAgent(t *testing.T, baseURL, secret, deviceID string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(baseURL, "http")
	if deviceID != "" {
		wsURL += "?deviceId=" + deviceID
	}
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+secret)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("dial agent %q failed: %v", deviceID, err)
	}
	return conn
}

func TestMultiDeviceConcurrentConnectionsAndIsolation(t *testing.T) {
	hub := NewHub("test-secret")
	srv := httptest.NewServer(http.HandlerFunc(hub.HandleWS))
	defer srv.Close()

	// Connect MacBook (no query param, default macbook) + OPPO A58 simultaneously.
	macConn := dialTestAgent(t, srv.URL, "test-secret", "")
	defer macConn.Close()
	hpConn := dialTestAgent(t, srv.URL, "test-secret", "oppo-a58")
	defer hpConn.Close()

	if err := macConn.WriteJSON(map[string]any{
		"type":         "register_tools",
		"deviceId":     "macbook",
		"label":        "MacBook Pro",
		"ttsAvailable": true,
		"vncAvailable": true,
		"tools": []map[string]any{
			{"name": "mac_ping", "description": "ping", "requiresConfirmation": false, "parametersSchema": json.RawMessage(`{"type":"object"}`)},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := hpConn.WriteJSON(map[string]any{
		"type":     "register_tools",
		"deviceId": "oppo-a58",
		"label":    "OPPO A58 Standby",
		"tools":    []any{},
	}); err != nil {
		t.Fatal(err)
	}

	if err := macConn.WriteJSON(map[string]any{
		"type": "telemetry",
		"host": domain.LocalHostInfo{Hostname: "MacBook-Pro-8.local", CPUCores: 8},
	}); err != nil {
		t.Fatal(err)
	}
	if err := hpConn.WriteJSON(map[string]any{
		"type": "standby_telemetry",
		"standby": domain.StandbyDeviceSnapshot{
			DeviceID: "oppo-a58",
			Label:    "OPPO A58 Standby",
			Hostname: "oppo-a58",
			OSVersion: "Android 15 (Termux)",
			Arch:     "arm64",
			Failover: domain.StandbyFailoverState{Mode: "standby"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hub.Status().Connected &&
			hub.DeviceStatus("oppo-a58").Connected &&
			hub.Snapshot().Host != nil &&
			hub.StandbyInfo("oppo-a58").Snapshot != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if !hub.Status().Connected || !hub.DeviceStatus("oppo-a58").Connected {
		t.Fatalf("expected both macbook (%v) and oppo-a58 (%v) connected", hub.Status().Connected, hub.DeviceStatus("oppo-a58").Connected)
	}
	if devs := hub.ConnectedDevices(); len(devs) != 2 || devs[0] != "macbook" || devs[1] != "oppo-a58" {
		t.Fatalf("unexpected ConnectedDevices: %v", devs)
	}
	if ttsOK, _ := hub.TTSStatus(); !ttsOK {
		t.Fatalf("expected MacBook TTS still available")
	}
	if macOK, vncOK := hub.VNCStatus(); !macOK || !vncOK {
		t.Fatalf("expected MacBook VNC still available (mac=%v, vnc=%v)", macOK, vncOK)
	}
	if snap := hub.Snapshot(); snap.Host == nil || snap.Host.Hostname != "MacBook-Pro-8.local" {
		t.Fatalf("unexpected Mac snapshot: %+v", snap.Host)
	}
	hpInfo := hub.StandbyInfo("oppo-a58")
	if !hpInfo.Connected || hpInfo.Snapshot == nil || hpInfo.Snapshot.Hostname != "oppo-a58" {
		t.Fatalf("unexpected standby info: %+v", hpInfo)
	}

	// Echo RPC on oppo-a58 independently from macbook.
	go func() {
		for {
			_, raw, err := hpConn.ReadMessage()
			if err != nil {
				return
			}
			var cmd struct {
				Type  string `json:"type"`
				ReqID string `json:"reqId"`
				Kind  string `json:"kind"`
			}
			if json.Unmarshal(raw, &cmd) == nil && cmd.Type == "cmd" {
				_ = hpConn.WriteJSON(map[string]any{
					"type":  "cmd_result",
					"reqId": cmd.ReqID,
					"ok":    true,
					"data":  map[string]string{"kind": cmd.Kind, "dev": "oppo-a58"},
				})
			}
		}
	}()

	rawRes, err := hub.SendCommandToDevice("oppo-a58", CommandPayload{Kind: "sync_now"}, 2*time.Second)
	if err != nil {
		t.Fatalf("SendCommandToDevice(oppo-a58) failed: %v", err)
	}
	if !strings.Contains(string(rawRes), `"sync_now"`) {
		t.Fatalf("unexpected RPC response: %s", string(rawRes))
	}

	// Disconnecting oppo-a58 must leave macbook connected and retain standby last snapshot.
	_ = hpConn.Close()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !hub.DeviceStatus("oppo-a58").Connected {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if hub.DeviceStatus("oppo-a58").Connected {
		t.Fatalf("expected oppo-a58 disconnected")
	}
	if !hub.Status().Connected {
		t.Fatalf("expected macbook to remain connected when oppo-a58 disconnects")
	}
	hpOffline := hub.StandbyInfo("oppo-a58")
	if hpOffline.Connected || hpOffline.Snapshot == nil || hpOffline.LastSeenAt == nil {
		t.Fatalf("expected offline standby info to keep last snapshot & lastSeenAt: %+v", hpOffline)
	}

	// Reconnecting oppo-a58 succeeds cleanly without disturbing macbook.
	hpConn2 := dialTestAgent(t, srv.URL, "test-secret", "oppo-a58")
	defer hpConn2.Close()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hub.DeviceStatus("oppo-a58").Connected {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !hub.DeviceStatus("oppo-a58").Connected || !hub.Status().Connected {
		t.Fatalf("expected both devices online after reconnect")
	}
}

func TestVerifyAgentRequest(t *testing.T) {
	hub := NewHub("top-secret")
	req := httptest.NewRequest(http.MethodGet, "/api/agent/sync/manifest", nil)
	if hub.VerifyAgentRequest(req) {
		t.Fatalf("expected unauthenticated request to fail")
	}
	req.Header.Set("Authorization", "Bearer wrong")
	if hub.VerifyAgentRequest(req) {
		t.Fatalf("expected wrong token to fail")
	}
	req.Header.Set("Authorization", "Bearer top-secret")
	if !hub.VerifyAgentRequest(req) {
		t.Fatalf("expected valid token to succeed")
	}
}

func TestPerDeviceTokenAuthTouchLastSeenAndDisconnect(t *testing.T) {
	ctx := context.Background()
	devStore := devices.NewStore(nil)
	if err := devStore.EnsureSeedDevices(ctx, "neolite", "neolite", true); err != nil {
		t.Fatal(err)
	}
	if _, err := devStore.CreateDevice(ctx, devices.CreateDeviceInput{
		ID:   "win-box",
		Name: "Windows Box",
		Kind: devices.KindWorkstation,
	}); err != nil {
		t.Fatal(err)
	}
	en, err := devStore.CreateEnrollmentToken(ctx, "win-box", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ex, err := devStore.ExchangeEnrollmentToken(ctx, en.Token)
	if err != nil {
		t.Fatal(err)
	}

	hub := NewHub("legacy-secret")
	hub.SetDeviceStore(devStore)
	srv := httptest.NewServer(http.HandlerFunc(hub.HandleWS))
	defer srv.Close()

	// Legacy secret must be rejected for newly enrolled win-box.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?deviceId=win-box"
	badHdr := http.Header{}
	badHdr.Set("Authorization", "Bearer legacy-secret")
	if _, resp, derr := websocket.DefaultDialer.Dial(wsURL, badHdr); derr == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 with legacy secret on enrolled device, got resp=%v err=%v", resp, derr)
	}

	// Per-device token succeeds.
	conn := dialTestAgent(t, srv.URL, ex.Token, "win-box")
	defer conn.Close()

	_ = conn.WriteJSON(map[string]any{
		"type":         "register_tools",
		"deviceId":     "win-box",
		"label":        "Windows Box",
		"os":           "windows",
		"arch":         "amd64",
		"kind":         "workstation",
		"capabilities": []string{"telemetry", "terminal", "shell"},
		"tools":        []any{},
	})
	_ = conn.WriteJSON(map[string]any{
		"type": "telemetry",
		"hostServices": []domain.HostServiceInfo{
			{ID: "win:Spooler", Name: "Spooler", Kind: "windows-service", Status: "running"},
		},
	})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hub.DeviceStatus("win-box").Connected && len(hub.GetDeviceSnapshot("win-box").HostServices) == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(hub.GetDeviceSnapshot("win-box").HostServices) != 1 {
		t.Fatalf("expected hostServices stored in snapshot")
	}
	stored, err := devStore.GetDevice(ctx, "win-box")
	if err != nil || stored.OS != "windows" || stored.Arch != "amd64" || stored.LastSeenAt == nil {
		t.Fatalf("expected TouchLastSeen metadata updated in devStore, got %+v err=%v", stored, err)
	}

	// DisconnectDevice drops active WS immediately.
	hub.DisconnectDevice("win-box")
	if hub.DeviceStatus("win-box").Connected {
		t.Fatalf("expected win-box disconnected after DisconnectDevice")
	}
}

func TestPTYMultiplexingRoundtrip(t *testing.T) {
	hub := NewHub("pty-secret")
	srv := httptest.NewServer(http.HandlerFunc(hub.HandleWS))
	defer srv.Close()

	conn := dialTestAgent(t, srv.URL, "pty-secret", "linux-node")
	defer conn.Close()

	deadline := time.Now().Add(2 * time.Second)
	for !hub.DeviceStatus("linux-node").Connected && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	go func() {
		for {
			mt, raw, rerr := conn.ReadMessage()
			if rerr != nil {
				return
			}
			if mt == websocket.BinaryMessage && len(raw) >= 18 {
				sid := strings.TrimRight(string(raw[:16]), "\x00 ")
				flags := binary.BigEndian.Uint16(raw[16:18])
				if (flags & FrameFlagPTYData) != 0 {
					out := append([]byte("OUT:"), raw[18:]...)
					frame := make([]byte, 18+len(out))
					copy(frame[:16], sid)
					binary.BigEndian.PutUint16(frame[16:18], FrameFlagPTYData)
					copy(frame[18:], out)
					_ = conn.WriteMessage(websocket.BinaryMessage, frame)
				}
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
					_ = conn.WriteJSON(map[string]any{
						"type":     "pty_ready",
						"streamId": ctrl.StreamID,
						"shell":    "/bin/bash",
						"cols":     ctrl.Cols,
						"rows":     ctrl.Rows,
					})
				case "pty_close":
					_ = conn.WriteJSON(map[string]any{
						"type":     "pty_close",
						"streamId": ctrl.StreamID,
						"reason":   "closed",
					})
				}
			}
		}
	}()

	sid := "pty-stream-12345"
	ch := hub.SubscribePTY(sid)
	defer hub.UnsubscribePTY(sid)

	if err := hub.OpenPTY("linux-node", sid, 100, 32, "/bin/bash"); err != nil {
		t.Fatal(err)
	}
	ev := <-ch
	if !ev.Ready || ev.Shell != "/bin/bash" || ev.Cols != 100 {
		t.Fatalf("expected pty_ready event, got %+v", ev)
	}

	if err := hub.SendPTYInput("linux-node", sid, []byte("whoami\n")); err != nil {
		t.Fatal(err)
	}
	evData := <-ch
	if string(evData.Data) != "OUT:whoami\n" {
		t.Fatalf("expected echoed PTY output, got %q", string(evData.Data))
	}

	if err := hub.ResizePTY("linux-node", sid, 120, 40); err != nil {
		t.Fatal(err)
	}
	if err := hub.ClosePTY("linux-node", sid, "done"); err != nil {
		t.Fatal(err)
	}
	evClose := <-ch
	if !evClose.Closed {
		t.Fatalf("expected pty_close event, got %+v", evClose)
	}
}
