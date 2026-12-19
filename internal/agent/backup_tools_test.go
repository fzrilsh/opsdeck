package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"opsdeck/internal/agenthub"
	"opsdeck/internal/backup"
	"opsdeck/internal/config"
	"opsdeck/internal/domain"
)

type mockBackupExec struct {
	mu           sync.Mutex
	calls        [][]string
	clusterState *backup.ClusterState
	snapshots    []map[string]any
	checkOut     string
	pruneOut     string
}

func (m *mockBackupExec) Run(ctx context.Context, env []string, name string, args ...string) ([]byte, []byte, error) {
	return m.RunWithStdin(ctx, env, nil, name, args...)
}

func (m *mockBackupExec) RunWithStdin(_ context.Context, _ []string, stdin []byte, name string, args ...string) ([]byte, []byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	line := append([]string{name}, args...)
	m.calls = append(m.calls, line)

	joined := strings.Join(args, " ")
	switch name {
	case "rclone":
		if len(args) >= 2 && args[0] == "cat" && strings.HasSuffix(args[1], "_cluster_state.json") {
			if m.clusterState == nil {
				return nil, []byte("not found"), errors.New("not found")
			}
			b, _ := json.Marshal(m.clusterState)
			return b, nil, nil
		}
		if len(args) >= 2 && args[0] == "cat" && strings.HasSuffix(args[1], "_backup.lock") {
			return nil, []byte("not found"), errors.New("not found")
		}
		if len(args) >= 2 && args[0] == "rcat" && strings.HasSuffix(args[1], "_cluster_state.json") {
			var st backup.ClusterState
			if err := json.Unmarshal(stdin, &st); err == nil {
				m.clusterState = &st
			}
			return nil, nil, nil
		}
		return []byte(""), nil, nil

	case "restic":
		if strings.Contains(joined, "snapshots") {
			b, _ := json.Marshal(m.snapshots)
			return b, nil, nil
		}
		if strings.Contains(joined, "check") {
			out := m.checkOut
			if out == "" {
				out = "no errors were found"
			}
			return []byte(out), nil, nil
		}
		if strings.Contains(joined, "forget") {
			out := m.pruneOut
			if out == "" {
				out = "kept 7 snapshots"
			}
			return []byte(out), nil, nil
		}
		if strings.Contains(joined, "backup") {
			return []byte(`{"message_type":"summary","snapshot_id":"snap-test-001","total_bytes_processed":4096}`), nil, nil
		}
	case "pg_restore":
		return []byte("1; 0 0 TABLE public items"), nil, nil
	}
	return []byte("ok"), nil, nil
}

func setupBackupTestEnv(t *testing.T, withStandby bool) (
	*ToolRegistry,
	*backup.Manager,
	*agenthub.Hub,
	*mockBackupExec,
	*[]string,
	*sync.Mutex,
) {
	t.Helper()
	dataDir := t.TempDir()
	stageBase := t.TempDir()
	execMock := &mockBackupExec{
		clusterState: &backup.ClusterState{
			LastSuccessAt:  time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339),
			LastRunner:     backup.RunnerBiznet,
			SnapshotID:     "snap-prev-99",
			SizeBytes:      1024 * 1024,
			KeyFingerprint: "sha256:0123456789abcdef",
		},
		snapshots: []map[string]any{
			{
				"id":       "1111111122222222",
				"short_id": "11111111",
				"time":     "2026-12-18T03:00:00Z",
				"hostname": "opsdeck-cluster",
				"tags":     []string{"runner:biznet"},
				"paths":    []string{"/tmp/stage"},
			},
			{
				"id":       "3333333344444444",
				"short_id": "33333333",
				"time":     "2026-12-17T03:00:00Z",
				"hostname": "opsdeck-cluster",
				"tags":     []string{"runner:oppo-a58", "failover"},
				"paths":    []string{"/tmp/stage"},
			},
		},
	}

	mgr, err := backup.NewManager(backup.ManagerConfig{
		DataDir:      dataDir,
		RunnerName:   backup.RunnerBiznet,
		Executor:     execMock,
		StageBaseDir: stageBase,
		LookPath:     func(string) (string, error) { return "/usr/bin/mock", nil },
		DBDumper: func(_ context.Context, destDir string) ([]string, error) {
			p := filepath.Join(destDir, "opsdeck.dump")
			if err := os.WriteFile(p, []byte("PGDMP_DUMMY"), 0600); err != nil {
				return nil, err
			}
			return []string{p}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	hub := agenthub.NewHub("test-agent-secret")
	var hpCmds []string
	var hpCmdMu sync.Mutex

	if withStandby {
		srv := httptest.NewServer(http.HandlerFunc(hub.HandleWS))
		t.Cleanup(srv.Close)

		wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?deviceId=oppo-a58"
		hdr := http.Header{}
		hdr.Set("Authorization", "Bearer test-agent-secret")
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
		if err != nil {
			t.Fatalf("dial standby ws failed: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })

		if err := conn.WriteJSON(map[string]any{
			"type":     "register_tools",
			"deviceId": "oppo-a58",
			"label":    "OPPO A58 Standby",
			"tools":    []any{},
		}); err != nil {
			t.Fatal(err)
		}
		lastSyncOK := "2026-12-18T10:00:00Z"
		if err := conn.WriteJSON(map[string]any{
			"type":     "standby_telemetry",
			"deviceId": "oppo-a58",
			"standby": domain.StandbyDeviceSnapshot{
				DeviceID:          "oppo-a58",
				Label:             "OPPO A58 Standby",
				Hostname:          "oppo-a58",
				OSVersion:         "Android 15 (Termux)",
				Arch:              "arm64",
				UptimeSeconds:     7200,
				MemoryTotalBytes:  6 * 1024 * 1024 * 1024,
				MemoryUsedBytes:   2 * 1024 * 1024 * 1024,
				MemoryUsedPercent: 33.3,
				Storage: &domain.DiskInfo{
					Mount:          "/data/data/com.termux/files/home/srv",
					Label:          "~/srv",
					TotalBytes:     64 * 1024 * 1024 * 1024,
					UsedBytes:      12 * 1024 * 1024 * 1024,
					AvailableBytes: 52 * 1024 * 1024 * 1024,
					UsedPercent:    18.75,
				},
				Services: []domain.StandbyServiceStatus{
					{Name: "postgres", State: "running"},
					{Name: "caddy", State: "running"},
					{Name: "whanjir-backend", State: "running"},
					{Name: "pr-social", State: "running"},
				},
				HealthChecks: []domain.StandbyHealthCheck{
					{Name: "postgres", Target: "127.0.0.1:5432", Healthy: true, LatencyMs: 2},
					{Name: "portfolio", Target: "http://127.0.0.1:8081/", Healthy: true, LatencyMs: 4},
					{Name: "whanjir-backend", Target: "http://127.0.0.1:8082/health", Healthy: true, LatencyMs: 6},
					{Name: "pr-social", Target: "http://127.0.0.1:8083/health", Healthy: true, LatencyMs: 5},
				},
				Failover: domain.StandbyFailoverState{
					FailoverActive: true,
					FailoverSince:  "2026-12-18T09:00:00Z",
					DBDirtyLock:    true,
					DBDirtySince:   "2026-12-18T09:05:00Z",
					Mode:           "failover",
				},
				Sync: domain.StandbySyncStatus{
					Running:       false,
					State:         "idle",
					LastSuccessAt: &lastSyncOK,
					PGDatabases:   []string{"opsdeck", "whanjir"},
				},
				CollectedAt: "2026-12-18T10:05:00Z",
			},
		}); err != nil {
			t.Fatal(err)
		}

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			info := hub.StandbyInfo("oppo-a58")
			if info.Connected && info.Snapshot != nil {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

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
					hpCmdMu.Lock()
					hpCmds = append(hpCmds, cmd.Kind)
					hpCmdMu.Unlock()
					_ = conn.WriteJSON(map[string]any{
						"type":  "cmd_result",
						"reqId": cmd.ReqID,
						"ok":    true,
						"data":  map[string]any{"kind": cmd.Kind, "accepted": true},
					})
				}
			}
		}()
	}

	reg := NewToolRegistry()
	RegisterBuiltinTools(reg, BuiltinDeps{
		Config: config.ServerConfig{DataDir: dataDir},
		Hub:    hub,
		Backup: mgr,
	})

	return reg, mgr, hub, execMock, &hpCmds, &hpCmdMu
}

func execApproved(t *testing.T, reg *ToolRegistry, name string, args json.RawMessage) string {
	t.Helper()
	out, status, _, _, err := reg.Execute(context.Background(), "sess_test", name, args, func(req ConfirmationRequest) {
		go func() {
			_ = reg.ResolveConfirmation(req.ApprovalID, true, nil)
		}()
	})
	if err != nil {
		t.Fatalf("tool %s failed: status=%s err=%v out=%s", name, status, err, out)
	}
	if status != "done" {
		t.Fatalf("tool %s expected status done, got %s (%s)", name, status, out)
	}
	return out
}

func TestBackupToolRegistrationAndConfirmationFlags(t *testing.T) {
	reg, _, _, _, _, _ := setupBackupTestEnv(t, false)
	specs := make(map[string]ToolSpec)
	for _, s := range reg.ListSpecs() {
		specs[s.Name] = s
	}

	readOnly := []string{
		"get_system_overview",
		"list_devices",
		"get_device_telemetry",
		"get_backup_status",
		"list_backup_snapshots",
		"get_standby_status",
	}
	for _, name := range readOnly {
		s, ok := specs[name]
		if !ok {
			t.Fatalf("missing expected read-only tool %q", name)
		}
		if s.RequiresConfirmation {
			t.Fatalf("expected %q RequiresConfirmation=false", name)
		}
	}

	actionTools := []string{
		"trigger_offsite_backup",
		"verify_backup_integrity",
		"trigger_standby_sync",
		"update_backup_config",
		"prune_backup_snapshots",
	}
	for _, name := range actionTools {
		s, ok := specs[name]
		if !ok {
			t.Fatalf("missing expected action tool %q", name)
		}
		if !s.RequiresConfirmation {
			t.Fatalf("expected %q RequiresConfirmation=true", name)
		}
	}

	// Verify rejection prevents action execution.
	out, status, _, _, err := reg.Execute(context.Background(), "sess_1", "prune_backup_snapshots", nil, func(req ConfirmationRequest) {
		go func() {
			_ = reg.ResolveConfirmation(req.ApprovalID, false, nil)
		}()
	})
	if err != nil || status != "rejected" {
		t.Fatalf("expected rejection for prune_backup_snapshots, got status=%q err=%v out=%q", status, err, out)
	}
}

func TestUpdatedOverviewListDevicesAndTelemetryIncludeStandbyAndBackup(t *testing.T) {
	reg, mgr, _, _, _, _ := setupBackupTestEnv(t, true)
	rcloneBody := "[gdrive]\ntype = drive\n"
	if _, err := mgr.UpdateConfig(backup.ConfigUpdateRequest{RcloneConf: &rcloneBody}); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}

	// 1. get_system_overview
	ovRaw := execApproved(t, reg, "get_system_overview", nil)
	var ov map[string]any
	if err := json.Unmarshal([]byte(ovRaw), &ov); err != nil {
		t.Fatalf("invalid overview json: %v", err)
	}
	standby, _ := ov["standby"].(map[string]any)
	if standby == nil || standby["online"] != true || standby["srvStorage"] == nil || standby["failover"] == nil {
		t.Fatalf("expected standby online/storage/failover in get_system_overview, got: %s", ovRaw)
	}
	if ov["offsiteBackup"] == nil || !strings.Contains(ovRaw, "snap-prev-99") {
		t.Fatalf("expected offsiteBackup summary in get_system_overview, got: %s", ovRaw)
	}

	// 2. list_devices
	devRaw := execApproved(t, reg, "list_devices", nil)
	var devs []map[string]any
	if err := json.Unmarshal([]byte(devRaw), &devs); err != nil {
		t.Fatalf("invalid list_devices json: %v", err)
	}
	var foundOppo, foundNeolite bool
	for _, d := range devs {
		if d["id"] == "oppo-a58" {
			foundOppo = true
			if d["online"] != true || d["memoryTotalBytes"] == nil || d["srvStorage"] == nil || d["failover"] == nil {
				t.Fatalf("unexpected oppo-a58 entry in list_devices: %+v", d)
			}
		}
		if d["id"] == "neolite" {
			foundNeolite = true
			if d["offsiteBackup"] == nil {
				t.Fatalf("expected offsiteBackup summary on neolite in list_devices: %+v", d)
			}
		}
	}
	if !foundOppo || !foundNeolite {
		t.Fatalf("expected both oppo-a58 and neolite in list_devices, got: %s", devRaw)
	}

	// 3. get_device_telemetry for oppo-a58 and neolite
	hpTelRaw := execApproved(t, reg, "get_device_telemetry", json.RawMessage(`{"device":"oppo-a58"}`))
	for _, want := range []string{`"online": true`, `"memoryUsedPercent": 33.3`, `"srvStorage"`, `"failoverActive": true`, `"dbDirtyLock": true`, `"offsiteBackup"`} {
		if !strings.Contains(hpTelRaw, want) {
			t.Fatalf("expected %s in oppo-a58 telemetry, got: %s", want, hpTelRaw)
		}
	}
	neoTelRaw := execApproved(t, reg, "get_device_telemetry", json.RawMessage(`{"device":"neolite"}`))
	if !strings.Contains(neoTelRaw, `"offsiteBackup"`) {
		t.Fatalf("expected offsiteBackup in neolite telemetry, got: %s", neoTelRaw)
	}
}

func TestBackupAndStandbyToolsEndToEnd(t *testing.T) {
	reg, mgr, _, execMock, hpCmds, hpCmdMu := setupBackupTestEnv(t, true)
	rcloneBody := "[gdrive]\ntype = drive\n"
	enabled := true
	if _, err := mgr.UpdateConfig(backup.ConfigUpdateRequest{
		Enabled:    &enabled,
		RcloneConf: &rcloneBody,
	}); err != nil {
		t.Fatalf("seed UpdateConfig failed: %v", err)
	}

	// 1. get_backup_status
	statusRaw := execApproved(t, reg, "get_backup_status", nil)
	for _, want := range []string{`"rootPath": "gdrive:opsdeck-backups"`, `"hasRcloneConfig": true`, `"keyFingerprint": "sha256:`, `"recoveryKeyDownloaded": false`, `"slaOverdue": false`} {
		if !strings.Contains(statusRaw, want) {
			t.Fatalf("get_backup_status missing %s: %s", want, statusRaw)
		}
	}

	// 2. list_backup_snapshots (filtered by runner)
	snapsRaw := execApproved(t, reg, "list_backup_snapshots", json.RawMessage(`{"limit":5,"runner":"oppo-a58","tag":"failover"}`))
	if !strings.Contains(snapsRaw, "33333333") || strings.Contains(snapsRaw, "11111111") {
		t.Fatalf("expected only oppo-a58 failover snapshot, got: %s", snapsRaw)
	}

	// 3. get_standby_status
	standbyRaw := execApproved(t, reg, "get_standby_status", nil)
	for _, want := range []string{`"connected": true`, `"failoverActive": true`, `"dbDirtyLock": true`, `"2026-12-18T10:00:00Z"`, `"pr-social"`} {
		if !strings.Contains(standbyRaw, want) {
			t.Fatalf("get_standby_status missing %s: %s", want, standbyRaw)
		}
	}

	// 4. trigger_standby_sync
	syncRaw := execApproved(t, reg, "trigger_standby_sync", nil)
	if !strings.Contains(syncRaw, `"sync_now"`) {
		t.Fatalf("unexpected trigger_standby_sync output: %s", syncRaw)
	}

	// 5. trigger_offsite_backup (oppo-a58 and biznet)
	hpTrigRaw := execApproved(t, reg, "trigger_offsite_backup", json.RawMessage(`{"runner":"oppo-a58"}`))
	if !strings.Contains(hpTrigRaw, `"dispatched": true`) || !strings.Contains(hpTrigRaw, `"backup_now"`) {
		t.Fatalf("unexpected trigger_offsite_backup(oppo-a58) output: %s", hpTrigRaw)
	}

	bizTrigRaw := execApproved(t, reg, "trigger_offsite_backup", json.RawMessage(`{"runner":"biznet"}`))
	if !strings.Contains(bizTrigRaw, `"runner": "biznet"`) {
		t.Fatalf("unexpected trigger_offsite_backup(biznet) output: %s", bizTrigRaw)
	}
	// Wait for async backup run to finish cleanly.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !mgr.PipelineState().Running {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 6. verify_backup_integrity
	verRaw := execApproved(t, reg, "verify_backup_integrity", nil)
	if !strings.Contains(verRaw, `"ok": true`) || !strings.Contains(verRaw, "no errors were found") {
		t.Fatalf("unexpected verify_backup_integrity output: %s", verRaw)
	}

	// 7. prune_backup_snapshots
	pruneRaw := execApproved(t, reg, "prune_backup_snapshots", nil)
	if !strings.Contains(pruneRaw, `"ok": true`) || !strings.Contains(pruneRaw, "kept 7 snapshots") {
		t.Fatalf("unexpected prune_backup_snapshots output: %s", pruneRaw)
	}

	// 8. update_backup_config: path validation, secret rejection, partial retention merge, and WS push
	if _, _, _, _, err := reg.Execute(context.Background(), "s1", "update_backup_config", json.RawMessage(`{"rootPath":"gdrive:../bad"}`), func(req ConfirmationRequest) {
		go func() { _ = reg.ResolveConfirmation(req.ApprovalID, true, nil) }()
	}); err == nil {
		t.Fatalf("expected path traversal rootPath to be rejected")
	}
	if _, _, _, _, err := reg.Execute(context.Background(), "s1", "update_backup_config", json.RawMessage(`{"rcloneConf":"[secret]"}`), func(req ConfirmationRequest) {
		go func() { _ = reg.ResolveConfirmation(req.ApprovalID, true, nil) }()
	}); err == nil {
		t.Fatalf("expected rcloneConf in update_backup_config to be rejected")
	}

	updRaw := execApproved(t, reg, "update_backup_config", json.RawMessage(`{
		"rootPath": "gdrive:opsdeck-prod",
		"scheduleTime": "04:15",
		"keepDaily": 14,
		"excludes": ["*.log", "node_modules/"],
		"hpBwLimit": "4M"
	}`))
	for _, want := range []string{`"rootPath": "gdrive:opsdeck-prod"`, `"scheduleTime": "04:15"`, `"keepDaily": 14`, `"keepWeekly": 4`, `"hpBwLimit": "4M"`, `"syncedToOppoA58": true`} {
		if !strings.Contains(updRaw, want) {
			t.Fatalf("update_backup_config missing %s: %s", want, updRaw)
		}
	}

	hpCmdMu.Lock()
	cmdsCopy := append([]string(nil), (*hpCmds)...)
	hpCmdMu.Unlock()
	joinedCmds := strings.Join(cmdsCopy, ",")
	for _, wantCmd := range []string{"sync_now", "backup_now", "sync_backup_config"} {
		if !strings.Contains(joinedCmds, wantCmd) {
			t.Fatalf("expected WS command %q sent to oppo-a58, got: %v", wantCmd, cmdsCopy)
		}
	}
	_ = execMock
}

func TestNoBackupSecretLeakAcrossAllTools(t *testing.T) {
	const sentinelResticPW = "SENTINEL_RESTIC_PASSWORD_DO_NOT_LEAK_948271"
	const sentinelRcloneToken = "SENTINEL_RCLONE_OAUTH_TOKEN_DO_NOT_LEAK_773311"

	reg, mgr, _, _, _, _ := setupBackupTestEnv(t, true)
	// Seed explicit sentinel RESTIC_PASSWORD into backup-secret.key and sentinel rclone.conf token via Store.
	keyPath := filepath.Join(mgr.Store().DataDir(), "backup-secret.key")
	if err := os.WriteFile(keyPath, []byte(sentinelResticPW+"\n"), 0600); err != nil {
		t.Fatalf("write sentinel secret key failed: %v", err)
	}
	rcloneWithSecret := "[gdrive]\ntype = drive\ntoken = {\"access_token\":\"" + sentinelRcloneToken + "\"}\n"
	if _, err := mgr.UpdateConfig(backup.ConfigUpdateRequest{RcloneConf: &rcloneWithSecret}); err != nil {
		t.Fatalf("UpdateConfig rclone failed: %v", err)
	}

	// Verify the store actually holds both sentinels so the leak check is meaningful.
	if pw, err := mgr.Store().ResticPassword(); err != nil || pw != sentinelResticPW {
		t.Fatalf("expected sentinel restic password in store, got %q err=%v", pw, err)
	}
	if rc, err := mgr.Store().RcloneConfigContent(); err != nil || !strings.Contains(rc, sentinelRcloneToken) {
		t.Fatalf("expected sentinel rclone token in store")
	}

	toolInvocations := []struct {
		name string
		args json.RawMessage
	}{
		{"get_system_overview", nil},
		{"list_devices", nil},
		{"get_device_telemetry", json.RawMessage(`{"device":"neolite"}`)},
		{"get_device_telemetry", json.RawMessage(`{"device":"oppo-a58"}`)},
		{"get_backup_status", nil},
		{"list_backup_snapshots", json.RawMessage(`{"limit":15}`)},
		{"get_standby_status", nil},
		{"update_backup_config", json.RawMessage(`{"scheduleTime":"03:30","keepDaily":10}`)},
		{"trigger_offsite_backup", json.RawMessage(`{"runner":"biznet"}`)},
		{"verify_backup_integrity", nil},
		{"trigger_standby_sync", nil},
		{"prune_backup_snapshots", nil},
	}

	for _, inv := range toolInvocations {
		out := execApproved(t, reg, inv.name, inv.args)
		if strings.Contains(out, sentinelResticPW) {
			t.Fatalf("SECRET LEAK in %s: output contained RESTIC_PASSWORD sentinel!\nOutput: %s", inv.name, out)
		}
		if strings.Contains(out, sentinelRcloneToken) {
			t.Fatalf("SECRET LEAK in %s: output contained rclone.conf token sentinel!\nOutput: %s", inv.name, out)
		}
	}

	// Wait for background trigger_offsite_backup goroutine before TempDir cleanup.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !mgr.PipelineState().Running {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestOrchestratorSystemPromptIncludesBackupSecurityRule(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	hub := agenthub.NewHub("secret")
	pool := NewProviderPool(store)
	mem := NewMemoryManager(store, pool)
	orch := NewOrchestrator(store, pool, mem, NewToolRegistry(), hub, nil)

	prompt := orch.buildSystemPrompt(nil, "")
	for _, want := range []string{"RESTIC_PASSWORD", "keyFingerprint", "recoveryKeyDownloaded", "Download Recovery Kit (PIN)"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected system prompt to mention %q, got:\n%s", want, prompt)
		}
	}
}
