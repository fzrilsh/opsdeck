package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"opsdeck/internal/agenthub"
	"opsdeck/internal/auth"
	"opsdeck/internal/backup"
	"opsdeck/internal/cache"
	"opsdeck/internal/config"
	"opsdeck/internal/domain"
)

type mockBackupExecutor struct {
	mu               sync.Mutex
	calls            [][]string
	clusterJSON      []byte
	uninitializedErr bool
}

func (m *mockBackupExecutor) Run(_ context.Context, _ []string, name string, args ...string) ([]byte, []byte, error) {
	m.mu.Lock()
	call := append([]string{name}, args...)
	m.calls = append(m.calls, call)
	m.mu.Unlock()

	if name == "rclone" && len(args) >= 2 && args[0] == "cat" {
		if strings.HasSuffix(args[1], "_cluster_state.json") && len(m.clusterJSON) > 0 {
			return m.clusterJSON, nil, nil
		}
		return nil, []byte("object not found"), context.Canceled
	}
	if name == "rclone" && len(args) >= 1 && args[0] == "lsf" {
		return []byte("repo/\n"), nil, nil
	}
	if name == "restic" && len(args) >= 2 && args[0] == "cat" && args[1] == "config" {
		return []byte("{}"), nil, nil
	}
	if name == "restic" && len(args) >= 1 && args[0] == "backup" {
		return []byte(`{"message_type":"summary","snapshot_id":"snap12345678","total_bytes_processed":2048}` + "\n"), nil, nil
	}
	if name == "restic" && len(args) >= 1 && args[0] == "snapshots" {
		if m.uninitializedErr {
			return nil, []byte("Fatal: repository does not exist: unable to open config file: <config/> does not exist"), context.Canceled
		}
		return []byte(`[
			{"id":"1111111122222222","short_id":"11111111","time":"2026-12-18T03:00:00Z","hostname":"opsdeck-cluster","tags":["runner:biznet"],"paths":["/tmp/stage"]},
			{"id":"3333333344444444","short_id":"33333333","time":"2026-12-17T03:00:00Z","hostname":"opsdeck-cluster","tags":["runner:oppo-a58","failover"],"paths":["/tmp/stage"]}
		]`), nil, nil
	}
	if name == "restic" && len(args) >= 1 && args[0] == "check" {
		return []byte("no errors were found\n"), nil, nil
	}
	if name == "restic" && len(args) >= 1 && args[0] == "forget" {
		return []byte("keep 1 snapshots\n"), nil, nil
	}
	return nil, nil, nil
}

func (m *mockBackupExecutor) RunWithStdin(ctx context.Context, env []string, _ []byte, name string, args ...string) ([]byte, []byte, error) {
	return m.Run(ctx, env, name, args...)
}

func newTestBackupServer(t *testing.T, exec *mockBackupExecutor) (*Server, http.Handler, *http.Cookie, *backup.Manager) {
	t.Helper()
	dataDir := t.TempDir()
	authMgr := auth.NewManagerWithDataDir("123456", "test-session-secret", dataDir)
	hub := agenthub.NewHub("agent-secret-xyz")
	bm, err := backup.NewManager(backup.ManagerConfig{
		DataDir:    dataDir,
		RunnerName: backup.RunnerBiznet,
		Executor:   exec,
		LookPath:   func(string) (string, error) { return "/usr/bin/true", nil },
	})
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	srv := NewServer(
		config.ServerConfig{DataDir: dataDir, AgentSecret: "agent-secret-xyz"},
		cache.New(),
		authMgr,
		hub,
		nil, nil, nil, nil, nil,
		bm,
	)
	handler := srv.Routes()

	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(`{"pin":"123456"}`)))
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed (%d): %s", loginRec.Code, loginRec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == auth.CookieName {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("missing session cookie")
	}
	return srv, handler, cookie, bm
}

func TestBackupStatusConfigAndSecretIsolation(t *testing.T) {
	exec := &mockBackupExecutor{}
	_, handler, cookie, bm := newTestBackupServer(t, exec)

	// Unauthenticated requests must be rejected with 401.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/backup/status"},
		{http.MethodPut, "/api/backup/config"},
		{http.MethodPost, "/api/backup/recovery-kit"},
		{http.MethodGet, "/api/backup/snapshots"},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s expected 401 unauthenticated, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// Root path validation must return 400 on traversal or metacharacter injection.
	for _, badRoot := range []string{
		"../escape",
		"gdrive:../secret",
		"gdrive:opsdeck;rm -rf /",
		"gdrive:/abs/path",
		"-flag:opsdeck",
		"nocolon",
	} {
		body, _ := json.Marshal(map[string]any{"rootPath": badRoot})
		req := httptest.NewRequest(http.MethodPut, "/api/backup/config", bytes.NewReader(body))
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("rootPath %q expected 400, got %d: %s", badRoot, rec.Code, rec.Body.String())
		}
	}

	// Valid PUT /api/backup/config with write-only rcloneConf must persist and never leak secrets.
	const rcloneSentinel = "SUPER_SECRET_RCLONE_TOKEN_DO_NOT_LEAK"
	updateBody, _ := json.Marshal(map[string]any{
		"enabled":      true,
		"rootPath":     "gdrive:opsdeck-backups",
		"scheduleTime": "03:30",
		"hpBwLimit":    "2M",
		"rcloneConf":   "[gdrive]\ntype = drive\ntoken = " + rcloneSentinel + "\n",
	})
	putReq := httptest.NewRequest(http.MethodPut, "/api/backup/config", bytes.NewReader(updateBody))
	putReq.AddCookie(cookie)
	putRec := httptest.NewRecorder()
	handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/backup/config expected 200, got %d: %s", putRec.Code, putRec.Body.String())
	}

	bundle, err := bm.SyncBundle()
	if err != nil {
		t.Fatalf("SyncBundle failed: %v", err)
	}
	if bundle.ResticPassword == "" {
		t.Fatal("expected generated restic password")
	}

	statusReq := httptest.NewRequest(http.MethodGet, "/api/backup/status", nil)
	statusReq.AddCookie(cookie)
	statusRec := httptest.NewRecorder()
	handler.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("GET /api/backup/status expected 200, got %d: %s", statusRec.Code, statusRec.Body.String())
	}

	for _, rawBody := range []string{putRec.Body.String(), statusRec.Body.String()} {
		if strings.Contains(rawBody, bundle.ResticPassword) {
			t.Fatalf("secret RESTIC_PASSWORD leaked in API response: %s", rawBody)
		}
		if strings.Contains(rawBody, rcloneSentinel) {
			t.Fatalf("secret rclone.conf leaked in API response: %s", rawBody)
		}
	}

	var statusView backup.BackupStatusView
	if err := json.Unmarshal(statusRec.Body.Bytes(), &statusView); err != nil {
		t.Fatal(err)
	}
	if !statusView.Config.Enabled || !statusView.Config.HasRcloneConfig || statusView.KeyFingerprint == "" {
		t.Fatalf("unexpected statusView: %+v", statusView)
	}
	if statusView.RecoveryKeyDownloaded {
		t.Fatal("expected recoveryKeyDownloaded=false initially")
	}
}

func TestBackupRecoveryKitPINGateAndAudit(t *testing.T) {
	exec := &mockBackupExecutor{}
	_, handler, cookie, bm := newTestBackupServer(t, exec)
	bundle, err := bm.SyncBundle()
	if err != nil {
		t.Fatal(err)
	}

	// Wrong PIN returns 401.
	wrongReq := httptest.NewRequest(http.MethodPost, "/api/backup/recovery-kit", bytes.NewBufferString(`{"pin":"000000"}`))
	wrongReq.RemoteAddr = "203.0.113.50:12345"
	wrongReq.AddCookie(cookie)
	wrongRec := httptest.NewRecorder()
	handler.ServeHTTP(wrongRec, wrongReq)
	if wrongRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong PIN, got %d", wrongRec.Code)
	}

	// Repeated wrong PINs from same IP trigger 429 rate-limit lockout.
	for i := 0; i < auth.MaxAttempts-1; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/backup/recovery-kit", bytes.NewBufferString(`{"pin":"000000"}`))
		req.RemoteAddr = "203.0.113.50:12345"
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d expected 401, got %d", i+2, rec.Code)
		}
	}
	lockReq := httptest.NewRequest(http.MethodPost, "/api/backup/recovery-kit", bytes.NewBufferString(`{"pin":"123456"}`))
	lockReq.RemoteAddr = "203.0.113.50:12345"
	lockReq.AddCookie(cookie)
	lockRec := httptest.NewRecorder()
	handler.ServeHTTP(lockRec, lockReq)
	if lockRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 lockout, got %d: %s", lockRec.Code, lockRec.Body.String())
	}

	// Valid PIN from another IP succeeds with Cache-Control: no-store, attachment header, and audit entry.
	okReq := httptest.NewRequest(http.MethodPost, "/api/backup/recovery-kit", bytes.NewBufferString(`{"pin":"123456"}`))
	okReq.RemoteAddr = "198.51.100.10:5555"
	okReq.AddCookie(cookie)
	okRec := httptest.NewRecorder()
	handler.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 recovery kit, got %d: %s", okRec.Code, okRec.Body.String())
	}
	if gotCC := okRec.Header().Get("Cache-Control"); gotCC != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", gotCC)
	}
	if gotCT := okRec.Header().Get("Content-Type"); !strings.HasPrefix(gotCT, "text/plain") {
		t.Fatalf("expected text/plain Content-Type, got %q", gotCT)
	}
	if gotCD := okRec.Header().Get("Content-Disposition"); gotCD != `attachment; filename="opsdeck-recovery-kit.txt"` {
		t.Fatalf("unexpected Content-Disposition: %q", gotCD)
	}
	kitBody := okRec.Body.String()
	if !strings.Contains(kitBody, bundle.ResticPassword) || !strings.Contains(kitBody, bundle.KeyFingerprint) {
		t.Fatal("recovery kit missing RESTIC_PASSWORD or keyFingerprint")
	}

	// Status should now show recoveryKeyDownloaded=true and audit entry with IP.
	statusReq := httptest.NewRequest(http.MethodGet, "/api/backup/status", nil)
	statusReq.AddCookie(cookie)
	statusRec := httptest.NewRecorder()
	handler.ServeHTTP(statusRec, statusReq)
	var sv backup.BackupStatusView
	if err := json.Unmarshal(statusRec.Body.Bytes(), &sv); err != nil {
		t.Fatal(err)
	}
	if !sv.RecoveryKeyDownloaded || len(sv.RecoveryAudit) != 1 || sv.RecoveryAudit[0].IP != "198.51.100.10" {
		t.Fatalf("unexpected recovery audit status: %+v", sv)
	}
}

func TestAgentBackupConfigBearerAndStandbyWSCommands(t *testing.T) {
	exec := &mockBackupExecutor{}
	srv, handler, cookie, bm := newTestBackupServer(t, exec)

	const rcloneText = "[gdrive]\ntype = drive\ntoken = agent-sync-secret\n"
	if _, err := bm.UpdateConfig(backup.ConfigUpdateRequest{
		RcloneConf: ptrStr(rcloneText),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Agent config endpoint rejects missing/wrong Bearer secret with 401.
	unauthRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/api/agent/backup/config", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without Bearer token, got %d", unauthRec.Code)
	}

	badRec := httptest.NewRecorder()
	badReq := httptest.NewRequest(http.MethodGet, "/api/agent/backup/config", nil)
	badReq.Header.Set("Authorization", "Bearer wrong-secret")
	handler.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong Bearer token, got %d", badRec.Code)
	}

	// 2. Valid Bearer returns 200 SyncBundle JSON with Cache-Control: no-store.
	okReq := httptest.NewRequest(http.MethodGet, "/api/agent/backup/config", nil)
	okReq.Header.Set("Authorization", "Bearer agent-secret-xyz")
	okRec := httptest.NewRecorder()
	handler.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 agent backup config, got %d: %s", okRec.Code, okRec.Body.String())
	}
	if okRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", okRec.Header().Get("Cache-Control"))
	}
	var gotBundle backup.SyncBundle
	if err := json.Unmarshal(okRec.Body.Bytes(), &gotBundle); err != nil {
		t.Fatal(err)
	}
	if gotBundle.ResticPassword == "" || !strings.Contains(gotBundle.RcloneConf, "agent-sync-secret") {
		t.Fatalf("incomplete SyncBundle: %+v", gotBundle)
	}

	// 3. Connect mock oppo-a58 WS client and verify sync_backup_config push + backup_now dispatch.
	wsSrv := httptest.NewServer(http.HandlerFunc(srv.hub.HandleWS))
	defer wsSrv.Close()

	wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http") + "?deviceId=oppo-a58"
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer agent-secret-xyz")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	receivedKinds := make(chan string, 8)
	go func() {
		for {
			_, raw, rerr := conn.ReadMessage()
			if rerr != nil {
				return
			}
			var cmd struct {
				Type  string `json:"type"`
				ReqID string `json:"reqId"`
				Kind  string `json:"kind"`
			}
			if json.Unmarshal(raw, &cmd) == nil && cmd.Type == "cmd" {
				receivedKinds <- cmd.Kind
				_ = conn.WriteJSON(map[string]any{
					"type":  "cmd_result",
					"reqId": cmd.ReqID,
					"ok":    true,
					"data":  map[string]any{"accepted": true, "kind": cmd.Kind},
				})
			}
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if srv.hub.DeviceStatus(agenthub.DefaultStandbyDeviceID).Connected {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// PUT /api/backup/config should push sync_backup_config to oppo-a58.
	putReq := httptest.NewRequest(http.MethodPut, "/api/backup/config", bytes.NewBufferString(`{"hpBwLimit":"3M"}`))
	putReq.AddCookie(cookie)
	putRec := httptest.NewRecorder()
	handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT config failed (%d): %s", putRec.Code, putRec.Body.String())
	}

	select {
	case kind := <-receivedKinds:
		if kind != "sync_backup_config" {
			t.Fatalf("expected sync_backup_config cmd, got %q", kind)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for sync_backup_config WS command")
	}

	// POST /api/backup/run with runner="oppo-a58" dispatches backup_now.
	runReq := httptest.NewRequest(http.MethodPost, "/api/backup/run", bytes.NewBufferString(`{"runner":"oppo-a58"}`))
	runReq.AddCookie(cookie)
	runRec := httptest.NewRecorder()
	handler.ServeHTTP(runRec, runReq)
	if runRec.Code != http.StatusOK {
		t.Fatalf("POST /api/backup/run oppo-a58 failed (%d): %s", runRec.Code, runRec.Body.String())
	}

	select {
	case kind := <-receivedKinds:
		if kind != "backup_now" {
			t.Fatalf("expected backup_now cmd, got %q", kind)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for backup_now WS command")
	}
}

func TestBackupActionsAndSnapshotsEndpoints(t *testing.T) {
	staleCluster, _ := json.Marshal(backup.ClusterState{
		LastSuccessAt: time.Now().UTC().Add(-40 * time.Hour).Format(time.RFC3339),
		LastRunner:    backup.RunnerBiznet,
		SnapshotID:    "old12345",
	})
	exec := &mockBackupExecutor{clusterJSON: staleCluster}
	_, handler, cookie, bm := newTestBackupServer(t, exec)

	if _, err := bm.UpdateConfig(backup.ConfigUpdateRequest{
		Enabled:    ptrBool(true),
		RcloneConf: ptrStr("[gdrive]\ntype = drive\n"),
	}); err != nil {
		t.Fatal(err)
	}

	// Test Drive
	testReq := httptest.NewRequest(http.MethodPost, "/api/backup/test", nil)
	testReq.AddCookie(cookie)
	testRec := httptest.NewRecorder()
	handler.ServeHTTP(testRec, testReq)
	if testRec.Code != http.StatusOK || !strings.Contains(testRec.Body.String(), `"ok":true`) {
		t.Fatalf("POST /api/backup/test unexpected (%d): %s", testRec.Code, testRec.Body.String())
	}

	// Init Repo
	initReq := httptest.NewRequest(http.MethodPost, "/api/backup/init", nil)
	initReq.AddCookie(cookie)
	initRec := httptest.NewRecorder()
	handler.ServeHTTP(initRec, initReq)
	if initRec.Code != http.StatusOK || !strings.Contains(initRec.Body.String(), `"ok":true`) {
		t.Fatalf("POST /api/backup/init unexpected (%d): %s", initRec.Code, initRec.Body.String())
	}

	// Verify Integrity
	verifyReq := httptest.NewRequest(http.MethodPost, "/api/backup/verify", nil)
	verifyReq.AddCookie(cookie)
	verifyRec := httptest.NewRecorder()
	handler.ServeHTTP(verifyRec, verifyReq)
	if verifyRec.Code != http.StatusOK || !strings.Contains(verifyRec.Body.String(), `"ok":true`) {
		t.Fatalf("POST /api/backup/verify unexpected (%d): %s", verifyRec.Code, verifyRec.Body.String())
	}

	// Prune Now
	pruneReq := httptest.NewRequest(http.MethodPost, "/api/backup/prune", nil)
	pruneReq.AddCookie(cookie)
	pruneRec := httptest.NewRecorder()
	handler.ServeHTTP(pruneRec, pruneReq)
	if pruneRec.Code != http.StatusOK || !strings.Contains(pruneRec.Body.String(), `"ok":true`) {
		t.Fatalf("POST /api/backup/prune unexpected (%d): %s", pruneRec.Code, pruneRec.Body.String())
	}

	// List Snapshots with runner filter
	snapReq := httptest.NewRequest(http.MethodGet, "/api/backup/snapshots?limit=10&runner=oppo-a58&tag=failover", nil)
	snapReq.AddCookie(cookie)
	snapRec := httptest.NewRecorder()
	handler.ServeHTTP(snapRec, snapReq)
	if snapRec.Code != http.StatusOK {
		t.Fatalf("GET /api/backup/snapshots failed (%d): %s", snapRec.Code, snapRec.Body.String())
	}
	var snapResp struct {
		Snapshots []backup.SnapshotInfo `json:"snapshots"`
	}
	if err := json.Unmarshal(snapRec.Body.Bytes(), &snapResp); err != nil {
		t.Fatal(err)
	}
	if len(snapResp.Snapshots) != 1 || snapResp.Snapshots[0].Runner != backup.RunnerOppoA58 || !snapResp.Snapshots[0].Failover {
		t.Fatalf("unexpected filtered snapshots: %+v", snapResp.Snapshots)
	}

	// Overview includes compact backup summary + backup-sla-overdue alert
	ovReq := httptest.NewRequest(http.MethodGet, "/api/overview", nil)
	ovReq.AddCookie(cookie)
	ovRec := httptest.NewRecorder()
	handler.ServeHTTP(ovRec, ovReq)
	if ovRec.Code != http.StatusOK {
		t.Fatalf("GET /api/overview failed (%d): %s", ovRec.Code, ovRec.Body.String())
	}
	var ov domain.OverviewPayload
	if err := json.Unmarshal(ovRec.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if ov.Backup == nil || !ov.Backup.Enabled || !ov.Backup.SLAOverdue || ov.Backup.SnapshotID != "old12345" {
		t.Fatalf("unexpected overview backup summary: %+v", ov.Backup)
	}
	foundSLA := false
	for _, al := range ov.Alerts {
		if al.ID == "backup-sla-overdue" {
			foundSLA = true
		}
	}
	if !foundSLA {
		t.Fatalf("expected backup-sla-overdue in overview alerts, got %+v", ov.Alerts)
	}

	// Run on Biznet (auto)
	runReq := httptest.NewRequest(http.MethodPost, "/api/backup/run", bytes.NewBufferString(`{"runner":"auto"}`))
	runReq.AddCookie(cookie)
	runRec := httptest.NewRecorder()
	handler.ServeHTTP(runRec, runReq)
	if runRec.Code != http.StatusOK || !strings.Contains(runRec.Body.String(), `"runner":"biznet"`) {
		t.Fatalf("POST /api/backup/run auto unexpected (%d): %s", runRec.Code, runRec.Body.String())
	}
}

func TestBackupSnapshotsUninitializedRepoReturns200(t *testing.T) {
	exec := &mockBackupExecutor{uninitializedErr: true}
	_, handler, cookie, bm := newTestBackupServer(t, exec)
	_, err := bm.UpdateConfig(backup.ConfigUpdateRequest{
		RootPath:   ptrStr("drive:02. Backup/Opsdeck's Backup"),
		RcloneConf: ptrStr("[drive]\ntype = drive\n"),
	})
	if err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/backup/snapshots?limit=20", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for uninitialized repo, got %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Snapshots       []backup.SnapshotInfo `json:"snapshots"`
		RepoInitialized bool                  `json:"repoInitialized"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if payload.RepoInitialized {
		t.Fatal("expected repoInitialized=false")
	}
	if len(payload.Snapshots) != 0 {
		t.Fatalf("expected empty snapshots, got %d", len(payload.Snapshots))
	}
}

func ptrStr(s string) *string { return &s }
func ptrBool(b bool) *bool    { return &b }
