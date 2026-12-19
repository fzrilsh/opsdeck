package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opsdeck/internal/backup"

	"github.com/gorilla/websocket"
)

type recordedCmd struct {
	env  []string
	name string
	args []string
}

type mockFollowerExec struct {
	mu           sync.Mutex
	calls        []recordedCmd
	clusterState *backup.ClusterState
	lock         *backup.BackupLock
	pgDBs        []string
	pgRestoreErr error
	verifyErr    error
	stagedFiles  []string
}

func (m *mockFollowerExec) Run(ctx context.Context, env []string, name string, args ...string) ([]byte, []byte, error) {
	return m.RunWithStdin(ctx, env, nil, name, args...)
}

func (m *mockFollowerExec) RunWithStdin(_ context.Context, env []string, stdin []byte, name string, args ...string) ([]byte, []byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	cpEnv := append([]string(nil), env...)
	cpArgs := append([]string(nil), args...)
	m.calls = append(m.calls, recordedCmd{env: cpEnv, name: name, args: cpArgs})

	switch name {
	case "psql":
		return []byte(strings.Join(m.pgDBs, "\n") + "\n"), nil, nil

	case "pg_dump":
		outIdx := slices.Index(args, "-f")
		if outIdx >= 0 && outIdx+1 < len(args) {
			if err := os.WriteFile(args[outIdx+1], []byte("PGDMP-mock-dump"), 0600); err != nil {
				return nil, []byte(err.Error()), err
			}
		}
		return nil, nil, nil

	case "pg_restore":
		if m.pgRestoreErr != nil {
			return nil, []byte(m.pgRestoreErr.Error()), m.pgRestoreErr
		}
		return []byte("123; 0 0 TABLE public users"), nil, nil

	case "rclone":
		if len(args) >= 2 && args[0] == "cat" {
			target := args[1]
			if strings.HasSuffix(target, "_cluster_state.json") {
				if m.clusterState == nil {
					return nil, []byte("not found"), os.ErrNotExist
				}
				b, _ := json.Marshal(m.clusterState)
				return b, nil, nil
			}
			if strings.HasSuffix(target, "_backup.lock") {
				if m.lock == nil {
					return nil, []byte("not found"), os.ErrNotExist
				}
				b, _ := json.Marshal(m.lock)
				return b, nil, nil
			}
		}
		if len(args) >= 2 && args[0] == "rcat" {
			target := args[1]
			if strings.HasSuffix(target, "_cluster_state.json") {
				var st backup.ClusterState
				if err := json.Unmarshal(stdin, &st); err == nil {
					m.clusterState = &st
				}
			}
			if strings.HasSuffix(target, "_backup.lock") {
				var lk backup.BackupLock
				if err := json.Unmarshal(stdin, &lk); err == nil {
					m.lock = &lk
				}
			}
			return nil, nil, nil
		}
		if len(args) >= 2 && args[0] == "deletefile" {
			if strings.HasSuffix(args[1], "_backup.lock") {
				m.lock = nil
			}
			return nil, nil, nil
		}
		return nil, nil, nil

	case "restic":
		if len(args) >= 2 && args[0] == "backup" {
			stageDir := args[1]
			var files []string
			_ = filepath.Walk(stageDir, func(p string, info os.FileInfo, err error) error {
				if err == nil && !info.IsDir() {
					rel, rerr := filepath.Rel(stageDir, p)
					if rerr == nil {
						files = append(files, filepath.ToSlash(rel))
					}
				}
				return nil
			})
			slices.Sort(files)
			m.stagedFiles = files
			return []byte(`{"message_type":"summary","snapshot_id":"abc12345","total_bytes_processed":4096}` + "\n"), nil, nil
		}
		if len(args) >= 1 && args[0] == "check" {
			if m.verifyErr != nil {
				return nil, []byte(m.verifyErr.Error()), m.verifyErr
			}
			return []byte("no errors were found"), nil, nil
		}
		return []byte("ok"), nil, nil
	}

	return nil, nil, nil
}

func testSyncBundle(enabled bool) backup.SyncBundle {
	cfg := backup.DefaultConfig()
	cfg.Enabled = enabled
	cfg.RootPath = "gdrive:opsdeck-backups"
	cfg.HPBwLimit = "3M"
	cfg.HasRcloneConfig = true
	return backup.SyncBundle{
		Config:         cfg,
		ResticPassword: "super-secret-restic-pass-sentinel",
		KeyFingerprint: backup.KeyFingerprint("super-secret-restic-pass-sentinel"),
		RcloneConf:     "[gdrive]\ntype = drive\ntoken = {\"access_token\":\"secret-rclone-token-sentinel\"}\n",
	}
}

func TestConfigAndSecretSyncPermissions(t *testing.T) {
	tempHome := t.TempDir()
	t.Setenv("HOME", tempHome)
	t.Setenv("OPSDECK_HP_BACKUP_DIR", "")

	bundle := testSyncBundle(true)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/backup/config" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer hp-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(bundle)
	}))
	defer hub.Close()

	cfg := HPConfig{
		HubHTTPURL:  hub.URL,
		AgentSecret: "hp-secret",
		DeviceID:    "oppo-a58",
		SrvDir:      t.TempDir(),
	}
	mgr, err := NewFollowerBackupManager(cfg, hub.Client(), "", &mockFollowerExec{}, nil)
	if err != nil {
		t.Fatalf("NewFollowerBackupManager failed: %v", err)
	}

	summary, err := mgr.SyncConfig(context.Background())
	if err != nil {
		t.Fatalf("SyncConfig failed: %v", err)
	}
	summaryJSON, _ := json.Marshal(summary)
	if strings.Contains(string(summaryJSON), "super-secret-restic-pass-sentinel") ||
		strings.Contains(string(summaryJSON), "secret-rclone-token-sentinel") {
		t.Fatalf("SyncConfig summary leaked secrets: %s", string(summaryJSON))
	}

	expectedDir := filepath.Join(tempHome, ".config", "opsdeck", "backup")
	dirInfo, err := os.Stat(expectedDir)
	if err != nil {
		t.Fatalf("stat backup dir: %v", err)
	}
	if dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("expected backup dir perm 0700, got %o", dirInfo.Mode().Perm())
	}

	for _, name := range []string{"backup-config.json", "backup-secret.key", "rclone.conf"} {
		p := filepath.Join(expectedDir, name)
		fi, serr := os.Stat(p)
		if serr != nil {
			t.Fatalf("stat %s: %v", name, serr)
		}
		if fi.Mode().Perm() != 0600 {
			t.Fatalf("expected %s perm 0600, got %o", name, fi.Mode().Perm())
		}
	}

	// Verify secret key and rclone.conf contents were persisted accurately.
	pw, err := mgr.Store().ResticPassword()
	if err != nil || pw != bundle.ResticPassword {
		t.Fatalf("unexpected restic password: %q (err=%v)", pw, err)
	}
	rc, err := mgr.Store().RcloneConfigContent()
	if err != nil || !strings.Contains(rc, "secret-rclone-token-sentinel") {
		t.Fatalf("unexpected rclone.conf content: %q (err=%v)", rc, err)
	}
}

func TestFollowerEligibilityAntiDoubleUpload(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	setupMgr := func(t *testing.T, wsConnected bool, failover bool, clusterState *backup.ClusterState, lock *backup.BackupLock) (*FollowerBackupManager, *mockFollowerExec, string) {
		t.Helper()
		srvDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(srvDir, "state"), 0755); err != nil {
			t.Fatal(err)
		}
		if failover {
			if err := os.WriteFile(filepath.Join(srvDir, "state", "failover.active"), []byte("active"), 0644); err != nil {
				t.Fatal(err)
			}
		}

		exec := &mockFollowerExec{
			clusterState: clusterState,
			lock:         lock,
			pgDBs:        []string{"appdb"},
		}
		mgr, err := NewFollowerBackupManager(
			HPConfig{DeviceID: "oppo-a58", SrvDir: srvDir, PGHost: "127.0.0.1", PGPort: 5432},
			nil,
			t.TempDir(),
			exec,
			func() bool { return wsConnected },
		)
		if err != nil {
			t.Fatal(err)
		}
		mgr.now = func() time.Time { return now }
		mgr.runner = backup.NewRunner(mgr.store, exec)
		mgr.diskFreeFn = func(string) (uint64, error) { return 10 << 30, nil }
		if err := mgr.store.ApplySyncBundle(testSyncBundle(true)); err != nil {
			t.Fatal(err)
		}
		return mgr, exec, srvDir
	}

	// 1. WS connected & failover inactive -> MUST NOT run (and does not even hit rclone).
	mgr, exec, _ := setupMgr(t, true, false, nil, nil)
	ran, _, err := mgr.CheckAndRunFollower(context.Background())
	if err != nil || ran {
		t.Fatalf("expected skip when WS connected and no failover, got ran=%v err=%v", ran, err)
	}
	if len(exec.calls) != 0 {
		t.Fatalf("expected 0 remote calls when WS connected and no failover, got %d", len(exec.calls))
	}

	// 2. WS disconnected, but successful backup 6h ago (<24h) -> MUST NOT run.
	recent := &backup.ClusterState{
		LastSuccessAt: now.Add(-6 * time.Hour).Format(time.RFC3339),
		LastRunner:    backup.RunnerBiznet,
	}
	mgr, _, _ = setupMgr(t, false, false, recent, nil)
	ran, _, err = mgr.CheckAndRunFollower(context.Background())
	if err != nil || ran {
		t.Fatalf("expected skip when cluster snapshot <24h old, got ran=%v err=%v", ran, err)
	}

	// 3. WS disconnected, >24h stale, but active lock held -> MUST NOT run.
	stale := &backup.ClusterState{
		LastSuccessAt: now.Add(-26 * time.Hour).Format(time.RFC3339),
		LastRunner:    backup.RunnerBiznet,
	}
	activeLock := &backup.BackupLock{
		Runner:     backup.RunnerBiznet,
		AcquiredAt: now.Add(-10 * time.Minute).Format(time.RFC3339),
		ExpiresAt:  now.Add(110 * time.Minute).Format(time.RFC3339),
		RunID:      "biznet-run-1",
	}
	mgr, _, _ = setupMgr(t, false, false, stale, activeLock)
	ran, _, err = mgr.CheckAndRunFollower(context.Background())
	if err != nil || ran {
		t.Fatalf("expected skip when _backup.lock is active, got ran=%v err=%v", ran, err)
	}

	// 4. WS disconnected, >24h stale, expired lock -> MUST run without failover tag.
	expiredLock := &backup.BackupLock{
		Runner:     backup.RunnerBiznet,
		AcquiredAt: now.Add(-4 * time.Hour).Format(time.RFC3339),
		ExpiresAt:  now.Add(-2 * time.Hour).Format(time.RFC3339),
		RunID:      "old-run",
	}
	mgr, exec, _ = setupMgr(t, false, false, stale, expiredLock)
	ran, _, err = mgr.CheckAndRunFollower(context.Background())
	if err != nil || !ran {
		t.Fatalf("expected follower run when disconnected + >24h + expired lock, got ran=%v err=%v", ran, err)
	}
	var sawResticBackup bool
	for _, c := range exec.calls {
		if c.name == "restic" && len(c.args) > 0 && c.args[0] == "backup" {
			sawResticBackup = true
			if !slices.Contains(c.env, "GOGC=20") {
				t.Fatalf("expected GOGC=20 in restic env: %v", c.env)
			}
			if !slices.Contains(c.args, "runner:oppo-a58") {
				t.Fatalf("expected runner:oppo-a58 tag: %v", c.args)
			}
			if slices.Contains(c.args, "failover") {
				t.Fatalf("did not expect failover tag when failover.active absent: %v", c.args)
			}
			if !slices.Contains(c.args, "rclone.args=serve restic --stdio --bwlimit=3M") {
				t.Fatalf("expected synced bwlimit 3M in restic args: %v", c.args)
			}
		}
	}
	if !sawResticBackup {
		t.Fatalf("expected restic backup call")
	}

	// 5. WS connected AND failover.active present + >24h stale -> MUST run WITH failover tag.
	mgr, exec, _ = setupMgr(t, true, true, stale, nil)
	ran, _, err = mgr.CheckAndRunFollower(context.Background())
	if err != nil || !ran {
		t.Fatalf("expected follower run when failover.active present + >24h, got ran=%v err=%v", ran, err)
	}
	var sawFailoverTag bool
	for _, c := range exec.calls {
		if c.name == "restic" && len(c.args) > 0 && c.args[0] == "backup" {
			if slices.Contains(c.args, "failover") && slices.Contains(c.args, "runner:oppo-a58") {
				sawFailoverTag = true
			}
		}
	}
	if !sawFailoverTag {
		t.Fatalf("expected both runner:oppo-a58 and failover tags when failover.active exists")
	}
}

func TestDiskGuardRejectsUnder3GB(t *testing.T) {
	srvDir := t.TempDir()
	exec := &mockFollowerExec{pgDBs: []string{"appdb"}}
	mgr, err := NewFollowerBackupManager(
		HPConfig{DeviceID: "oppo-a58", SrvDir: srvDir},
		nil,
		t.TempDir(),
		exec,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.store.ApplySyncBundle(testSyncBundle(true)); err != nil {
		t.Fatal(err)
	}
	mgr.diskFreeFn = func(string) (uint64, error) {
		return backup.DefaultHPMinFreeBytes - 1, nil
	}

	_, err = mgr.RunBackupNow(context.Background())
	if !errors.Is(err, backup.ErrInsufficientDisk) {
		t.Fatalf("expected ErrInsufficientDisk when <3GB free, got: %v", err)
	}
	if len(exec.calls) != 0 {
		t.Fatalf("expected 0 external commands when disk guard rejects, got %d", len(exec.calls))
	}
	if _, serr := os.Stat(filepath.Join(srvDir, ".backup-staging")); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("expected no staging directory created when disk guard rejects, got err=%v", serr)
	}
}

func TestStagingExcludesAndAtomicCleanup(t *testing.T) {
	srvDir := t.TempDir()
	mustWrite := func(rel, content string) {
		p := filepath.Join(srvDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// Included files
	mustWrite("backups/infra/compose.yml", "services: {}")
	mustWrite("apps/whanjir-backend/data/datasets/sensors.json", "{}")
	mustWrite("apps/whanjir-backend/data/outputs/flood.geojson", "{}")
	mustWrite("backups/pr-social-automation/data/state.json", "{}")
	mustWrite("backups/pr-social-automation/profiles/acct1/cookies.json", "{}")

	// Excluded by centralized excludes or AllowedSubdirs
	mustWrite("backups/infra/debug.log", "ignored log")
	mustWrite("backups/infra/node_modules/pkg/index.js", "ignored dep")
	mustWrite("backups/pr-social-automation/profiles/acct1/Cache/data_0", "ignored cache")
	mustWrite("backups/pr-social-automation/profiles/acct1/Service Worker/CacheStorage/x.bin", "ignored sw")
	mustWrite("apps/whanjir-backend/data/tmp_unlisted/skip.txt", "ignored subdir")

	exec := &mockFollowerExec{pgDBs: []string{"opsdb"}}
	mgr, err := NewFollowerBackupManager(
		HPConfig{DeviceID: "oppo-a58", SrvDir: srvDir, PGHost: "127.0.0.1", PGPort: 5432},
		nil,
		t.TempDir(),
		exec,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	mgr.diskFreeFn = func(string) (uint64, error) { return 10 << 30, nil }
	bundle := testSyncBundle(true)
	bundle.Config.HPBwLimit = "" // Verify default "2M" fallback
	if err := mgr.store.ApplySyncBundle(bundle); err != nil {
		t.Fatal(err)
	}

	res, err := mgr.RunBackupNow(context.Background())
	if err != nil {
		t.Fatalf("RunBackupNow failed: %v", err)
	}
	if res.SnapshotID != "abc12345" || res.Runner != backup.RunnerOppoA58 {
		t.Fatalf("unexpected RunResult: %+v", res)
	}

	// Verify staging dir was cleaned up.
	if _, serr := os.Stat(filepath.Join(srvDir, ".backup-staging")); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("expected staging dir cleaned up after backup, got err=%v", serr)
	}

	// Verify staged files include DB dump + allowed dirs, and omit excluded files.
	wantStaged := []string{
		"infra/compose.yml",
		"postgres/opsdb.dump",
		"pr_social/data/state.json",
		"pr_social/profiles/acct1/cookies.json",
		"whanjir_state/datasets/sensors.json",
		"whanjir_state/outputs/flood.geojson",
	}
	if !slices.Equal(exec.stagedFiles, wantStaged) {
		t.Fatalf("staged files mismatch:\ngot:  %v\nwant: %v", exec.stagedFiles, wantStaged)
	}

	// Verify default 2M bwlimit used when HPBwLimit is empty.
	var sawDefaultBW bool
	for _, c := range exec.calls {
		if c.name == "restic" && len(c.args) > 0 && c.args[0] == "backup" {
			if slices.Contains(c.args, "rclone.args=serve restic --stdio --bwlimit=2M") {
				sawDefaultBW = true
			}
		}
	}
	if !sawDefaultBW {
		t.Fatalf("expected default 2M bwlimit in restic backup args")
	}

	// Verify staging cleanup ALSO runs if pg_restore --list fails before upload.
	execFail := &mockFollowerExec{
		pgDBs:        []string{"opsdb"},
		pgRestoreErr: errors.New("corrupt dump header"),
	}
	mgr.runner = backup.NewRunner(mgr.store, execFail)
	mgr.exec = execFail
	_, err = mgr.RunBackupNow(context.Background())
	if err == nil || !strings.Contains(err.Error(), "pg_restore --list") {
		t.Fatalf("expected pg_restore --list error, got: %v", err)
	}
	if _, serr := os.Stat(filepath.Join(srvDir, ".backup-staging")); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("expected staging dir cleaned up on pg_restore failure, got err=%v", serr)
	}
	for _, c := range execFail.calls {
		if c.name == "restic" {
			t.Fatalf("restic must not run when pg_restore --list fails")
		}
	}
}

func TestWSBackupCommands(t *testing.T) {
	bundle := testSyncBundle(true)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/agent/backup/config" {
			_ = json.NewEncoder(w).Encode(bundle)
			return
		}
		http.NotFound(w, r)
	}))
	defer hub.Close()

	srvDir := t.TempDir()
	exec := &mockFollowerExec{pgDBs: []string{"appdb"}}
	cfg := HPConfig{
		HubHTTPURL:  hub.URL,
		AgentSecret: "hp-secret",
		DeviceID:    "oppo-a58",
		SrvDir:      srvDir,
	}
	backupMgr, err := NewFollowerBackupManager(cfg, hub.Client(), t.TempDir(), exec, nil)
	if err != nil {
		t.Fatal(err)
	}
	backupMgr.diskFreeFn = func(string) (uint64, error) { return 10 << 30, nil }

	resultsCh := make(chan map[string]any, 4)
	upgrader := websocket.Upgrader{}
	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, uerr := upgrader.Upgrade(w, r, nil)
		if uerr != nil {
			return
		}
		defer conn.Close()
		for {
			_, raw, rerr := conn.ReadMessage()
			if rerr != nil {
				return
			}
			var msg map[string]any
			if json.Unmarshal(raw, &msg) == nil {
				resultsCh <- msg
			}
		}
	}))
	defer wsSrv.Close()

	wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http")
	clientConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clientConn.Close()

	agent := &hpAgentClient{
		cfg:        cfg,
		httpClient: hub.Client(),
		backupMgr:  backupMgr,
		rootCtx:    context.Background(),
	}

	readCmdResult := func() map[string]any {
		t.Helper()
		select {
		case msg := <-resultsCh:
			raw, _ := json.Marshal(msg)
			if strings.Contains(string(raw), "super-secret-restic-pass-sentinel") ||
				strings.Contains(string(raw), "secret-rclone-token-sentinel") {
				t.Fatalf("WS cmd_result leaked backup secret: %s", string(raw))
			}
			return msg
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for cmd_result")
			return nil
		}
	}

	// 1. sync_backup_config
	agent.handleCommand(context.Background(), clientConn, "req-sync", "sync_backup_config")
	res1 := readCmdResult()
	if res1["reqId"] != "req-sync" || res1["ok"] != true {
		t.Fatalf("sync_backup_config failed: %+v", res1)
	}

	// 2. verify_backup
	agent.handleCommand(context.Background(), clientConn, "req-verify", "verify_backup")
	res2 := readCmdResult()
	if res2["reqId"] != "req-verify" || res2["ok"] != true {
		t.Fatalf("verify_backup failed: %+v", res2)
	}

	// 3. backup_now
	agent.handleCommand(context.Background(), clientConn, "req-backup", "backup_now")
	res3 := readCmdResult()
	if res3["reqId"] != "req-backup" || res3["ok"] != true {
		t.Fatalf("backup_now failed: %+v", res3)
	}

	// Wait for async backup_now goroutine to finish cleanly before TempDir cleanup.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !backupMgr.PipelineState().Running {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if backupMgr.PipelineState().Running {
		t.Fatalf("backup_now did not finish in time")
	}
}
