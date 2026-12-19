package backup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordedCmd struct {
	Name  string
	Args  []string
	Env   []string
	Stdin string
}

type fakeExecutor struct {
	mu           sync.Mutex
	cmds         []recordedCmd
	remoteFiles  map[string][]byte
	pgRestoreErr error
	resticErr    error
	verifyErr    error
	repoInited   bool
	snapshotsOut string
	backupOut    string
	backupHook   func(args []string)
}

func newFakeExecutor() *fakeExecutor {
	return &fakeExecutor{
		remoteFiles: make(map[string][]byte),
		backupOut: `{"message_type":"status","percent_done":0.5}` + "\n" +
			`{"message_type":"summary","snapshot_id":"abcdef1234567890","total_bytes_processed":4096}` + "\n",
	}
}

func (f *fakeExecutor) Run(ctx context.Context, env []string, name string, args ...string) ([]byte, []byte, error) {
	return f.RunWithStdin(ctx, env, nil, name, args...)
}

func (f *fakeExecutor) RunWithStdin(_ context.Context, env []string, stdin []byte, name string, args ...string) ([]byte, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	cpArgs := append([]string(nil), args...)
	cpEnv := append([]string(nil), env...)
	f.cmds = append(f.cmds, recordedCmd{
		Name:  name,
		Args:  cpArgs,
		Env:   cpEnv,
		Stdin: string(stdin),
	})

	switch name {
	case "pg_restore":
		if f.pgRestoreErr != nil {
			return nil, []byte("pg_restore: error: input file does not appear to be a valid archive"), f.pgRestoreErr
		}
		return []byte("; Archive created\n"), nil, nil

	case "rclone":
		if len(args) == 0 {
			return nil, []byte("missing rclone subcommand"), errors.New("exit 1")
		}
		switch args[0] {
		case "cat":
			target := args[len(args)-1]
			data, ok := f.remoteFiles[target]
			if !ok {
				return nil, []byte("ERROR : object not found"), errors.New("exit 3")
			}
			return append([]byte(nil), data...), nil, nil
		case "rcat":
			target := args[len(args)-1]
			f.remoteFiles[target] = append([]byte(nil), stdin...)
			return nil, nil, nil
		case "deletefile":
			target := args[len(args)-1]
			delete(f.remoteFiles, target)
			return nil, nil, nil
		case "lsf":
			return []byte("opsdeck-backups/\n"), nil, nil
		default:
			return nil, nil, nil
		}

	case "restic":
		if len(args) == 0 {
			return nil, []byte("missing restic subcommand"), errors.New("exit 1")
		}
		switch args[0] {
		case "cat":
			if f.repoInited {
				return []byte(`{"id":"repo1"}`), nil, nil
			}
			return nil, []byte("Is there a repository at the following location?"), errors.New("exit 10")
		case "init":
			if f.repoInited {
				return nil, []byte("config file already exists"), errors.New("exit 1")
			}
			f.repoInited = true
			return []byte("created restic repository"), nil, nil
		case "backup":
			if f.backupHook != nil {
				f.backupHook(cpArgs)
			}
			if f.resticErr != nil {
				return nil, []byte("upload failed"), f.resticErr
			}
			return []byte(f.backupOut), nil, nil
		case "forget":
			return []byte("removed 0 snapshots"), nil, nil
		case "check":
			if f.verifyErr != nil {
				return nil, []byte("pack corruption detected"), f.verifyErr
			}
			return []byte("no errors were found"), nil, nil
		case "snapshots":
			if f.snapshotsOut != "" {
				return []byte(f.snapshotsOut), nil, nil
			}
			return []byte("[]"), nil, nil
		}
	}
	return nil, nil, nil
}

func (f *fakeExecutor) called(name, subcmd string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.cmds {
		if c.Name == name && (subcmd == "" || (len(c.Args) > 0 && c.Args[0] == subcmd)) {
			return true
		}
	}
	return false
}

func TestValidateRootPath(t *testing.T) {
	valid := []string{
		"gdrive:opsdeck-backups",
		"gdrive_prod:opsdeck/backups/v2",
		"s3-backup:cluster-01/state",
		"my_remote_1:Backups/OpsDeck",
		"gdrive:opsdeck-backups/",
		"drive:02. Backup/Opsdeck's Backup",
	}
	for _, tc := range valid {
		if err := ValidateRootPath(tc); err != nil {
			t.Errorf("ValidateRootPath(%q) unexpected error: %v", tc, err)
		}
	}

	invalid := []string{
		"",
		"   ",
		"gdrive:",
		"gdrive:/",
		"gdrive:/abs/path",
		"gdrive:foo/../bar",
		"gdrive:..",
		"gdrive:foo/..",
		"gdrive:foo/./bar",
		"gdrive:foo//bar",
		" gdrive:opsdeck-backups",
		"gdrive:opsdeck-backups ",
		"gdrive: opsdeck-backups",
		"-gdrive:opsdeck-backups",
		"gdrive:-rf",
		"gdrive:foo/-rf",
		"gdrive:opsdeck;rm -rf /",
		"gdrive:opsdeck|cat /etc/passwd",
		"gdrive:opsdeck&whoami",
		"gdrive:opsdeck$(id)",
		"gdrive:opsdeck`id`",
		`gdrive:opsdeck"quote`,
		"gdrive:opsdeck\nnewline",
		"gdrive:opsdeck\x00null",
		`gdrive:opsdeck\backslash`,
		"no-colon-path",
		":missing-remote",
		"gdrive:foo:bar",
		"bad remote:opsdeck",
		"bad.remote:opsdeck",
		strings.Repeat("a", 65) + ":opsdeck",
	}
	for _, tc := range invalid {
		if err := ValidateRootPath(tc); err == nil {
			t.Errorf("ValidateRootPath(%q) expected error, got nil", tc)
		}
	}
}

func TestHelpersAndValidation(t *testing.T) {
	if got := RepoURL("gdrive:opsdeck-backups/"); got != "rclone:gdrive:opsdeck-backups/repo" {
		t.Fatalf("RepoURL mismatch: got %q", got)
	}
	if got := RepoURL("gdrive:opsdeck-backups"); got != "rclone:gdrive:opsdeck-backups/repo" {
		t.Fatalf("RepoURL mismatch: got %q", got)
	}

	fp := KeyFingerprint("super-secret-password")
	if !strings.HasPrefix(fp, "sha256:") || len(fp) != len("sha256:")+16 {
		t.Fatalf("unexpected KeyFingerprint format: %q", fp)
	}
	if fp != KeyFingerprint("super-secret-password") {
		t.Fatalf("KeyFingerprint not deterministic")
	}
	if KeyFingerprint("") != "" {
		t.Fatalf("expected empty fingerprint for empty password")
	}

	if err := ValidateScheduleTime("03:00"); err != nil {
		t.Fatalf("valid schedule rejected: %v", err)
	}
	if err := ValidateScheduleTime("24:00"); err == nil {
		t.Fatalf("invalid schedule 24:00 accepted")
	}
	if err := ValidateBwLimit("2M"); err != nil {
		t.Fatalf("valid bwlimit 2M rejected: %v", err)
	}
	if err := ValidateBwLimit("2M;rm -rf /"); err == nil {
		t.Fatalf("injection bwlimit accepted")
	}
}

func TestStoreKeyAutoGenPermissionsAndNoSecretInConfig(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	pw1, err := store.ResticPassword()
	if err != nil || len(pw1) < 40 {
		t.Fatalf("expected auto-generated 32-byte base64url password, got len=%d err=%v", len(pw1), err)
	}
	fp1, err := store.KeyFingerprint()
	if err != nil || fp1 != KeyFingerprint(pw1) {
		t.Fatalf("fingerprint mismatch: %q vs %q", fp1, KeyFingerprint(pw1))
	}

	// Check 0600 permissions on secret key and config file.
	for _, name := range []string{secretKeyFileName, configFileName} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if fi.Mode().Perm() != 0600 {
			t.Fatalf("expected %s mode 0600, got %o", name, fi.Mode().Perm())
		}
	}

	// Update config with write-only rclone.conf and verify secrets NEVER appear in backup-config.json.
	rcloneSecret := "[gdrive]\ntype = drive\ntoken = {\"access_token\":\"SENTINEL_TOKEN_123\"}\n"
	enabled := true
	cfg, err := store.UpdateConfig(ConfigUpdateRequest{
		Enabled:    &enabled,
		RcloneConf: &rcloneSecret,
	})
	if err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}
	if !cfg.HasRcloneConfig {
		t.Fatalf("expected HasRcloneConfig=true after writing rclone.conf")
	}

	rawCfg, err := os.ReadFile(filepath.Join(dir, configFileName))
	if err != nil {
		t.Fatalf("read backup-config.json: %v", err)
	}
	if strings.Contains(string(rawCfg), pw1) {
		t.Fatalf("SECURITY VIOLATION: RESTIC_PASSWORD leaked into backup-config.json")
	}
	if strings.Contains(string(rawCfg), "SENTINEL_TOKEN_123") {
		t.Fatalf("SECURITY VIOLATION: rclone.conf token leaked into backup-config.json")
	}

	// Reload store from disk and verify key persists unchanged.
	store2, err := NewStore(dir)
	if err != nil {
		t.Fatalf("reload NewStore failed: %v", err)
	}
	pw2, err := store2.ResticPassword()
	if err != nil || pw2 != pw1 {
		t.Fatalf("password changed across reload: %q != %q", pw2, pw1)
	}

	// SyncBundle + ApplySyncBundle to a second follower directory.
	bundle, err := store2.SyncBundle()
	if err != nil {
		t.Fatalf("SyncBundle failed: %v", err)
	}
	if bundle.ResticPassword != pw1 || !strings.Contains(bundle.RcloneConf, "SENTINEL_TOKEN_123") {
		t.Fatalf("SyncBundle missing expected secrets")
	}

	followerDir := filepath.Join(t.TempDir(), "hp-backup")
	followerStore, err := NewStore(followerDir)
	if err != nil {
		t.Fatalf("follower NewStore: %v", err)
	}
	if err := followerStore.ApplySyncBundle(bundle); err != nil {
		t.Fatalf("ApplySyncBundle: %v", err)
	}
	fpw, _ := followerStore.ResticPassword()
	if fpw != pw1 {
		t.Fatalf("follower password mismatch")
	}
	if !followerStore.HasRcloneConfig() {
		t.Fatalf("follower missing rclone.conf")
	}
}

func TestRecoveryKitAndAuditLog(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(ManagerConfig{
		DataDir:  dir,
		Executor: newFakeExecutor(),
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	rcloneSecret := "[gdrive]\ntype = drive\ntoken = TOP_SECRET_RCLONE\n"
	_, err = mgr.UpdateConfig(ConfigUpdateRequest{RcloneConf: &rcloneSecret})
	if err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	before := mgr.Status(context.Background())
	if before.RecoveryKeyDownloaded {
		t.Fatalf("expected RecoveryKeyDownloaded=false initially")
	}

	kit, err := mgr.DownloadRecoveryKit("192.168.1.50")
	if err != nil {
		t.Fatalf("DownloadRecoveryKit: %v", err)
	}

	pw, _ := mgr.Store().ResticPassword()
	fp, _ := mgr.Store().KeyFingerprint()
	for _, needle := range []string{
		pw,
		fp,
		"gdrive",
		"gdrive:opsdeck-backups",
		"rclone:gdrive:opsdeck-backups/repo",
		"macOS",
		"Linux",
		"restic restore latest",
	} {
		if !strings.Contains(kit, needle) {
			t.Errorf("recovery kit missing %q", needle)
		}
	}

	after := mgr.Status(context.Background())
	if !after.RecoveryKeyDownloaded {
		t.Fatalf("expected RecoveryKeyDownloaded=true after download")
	}
	if len(after.RecoveryAudit) != 1 || after.RecoveryAudit[0].IP != "192.168.1.50" {
		t.Fatalf("unexpected RecoveryAudit: %+v", after.RecoveryAudit)
	}

	// Verify status JSON NEVER leaks RESTIC_PASSWORD or rclone.conf token.
	statusJSON, _ := json.Marshal(after)
	if strings.Contains(string(statusJSON), pw) {
		t.Fatalf("SECURITY VIOLATION: RESTIC_PASSWORD appeared in BackupStatusView")
	}
	if strings.Contains(string(statusJSON), "TOP_SECRET_RCLONE") {
		t.Fatalf("SECURITY VIOLATION: rclone.conf appeared in BackupStatusView")
	}

	// Verify audit file mode is 0600 and persists across reload.
	fi, err := os.Stat(filepath.Join(dir, recoveryAuditFileName))
	if err != nil || fi.Mode().Perm() != 0600 {
		t.Fatalf("expected audit file 0600, err=%v mode=%v", err, fi.Mode().Perm())
	}
}

func TestShouldExcludePath(t *testing.T) {
	excludes := DefaultExcludes()

	excluded := []string{
		"profiles/default/Cache/data_0",
		"profiles/default/Code Cache/js/abc",
		"profiles/default/GPUCache/index",
		"profiles/default/ShaderCache/bin",
		"profiles/default/Service Worker/CacheStorage/entry1",
		"app/debug.log",
		"server.log",
		"web/node_modules/react/index.js",
		"node_modules",
		"Cache",
	}
	for _, p := range excluded {
		if !ShouldExcludePath(p, excludes) {
			t.Errorf("expected %q to be excluded", p)
		}
	}

	kept := []string{
		"datasets/prices.csv",
		"outputs/report.json",
		"profiles/default/Cookies",
		"profiles/default/Local Storage/leveldb/000003.log.bak",
		"data/opsdeck.db",
		"infra/docker-compose.yml",
	}
	for _, p := range kept {
		if ShouldExcludePath(p, excludes) {
			t.Errorf("expected %q NOT to be excluded", p)
		}
	}
}

func TestPipelineSuccessStateMachineExcludesAndCleanup(t *testing.T) {
	dataDir := t.TempDir()
	stageBase := t.TempDir()
	srcRoot := t.TempDir()

	// Create sample source tree with included & excluded files.
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(srcRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("whanjir/datasets/data.csv", "a,b\n1,2\n")
	mustWrite("whanjir/datasets/app.log", "ignored log")
	mustWrite("whanjir/outputs/out.json", `{"ok":true}`)
	mustWrite("whanjir/ignored_subdir/secret.txt", "should not be staged")
	mustWrite("pr_social/profiles/p1/Cookies", "cookie-bytes")
	mustWrite("pr_social/profiles/p1/Cache/blob", "cache-bytes")
	mustWrite("pr_social/profiles/p1/Service Worker/CacheStorage/chunk", "sw-bytes")
	mustWrite("pr_social/profiles/p1/node_modules/pkg/index.js", "nm-bytes")

	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	rcloneConf := "[gdrive]\ntype = drive\n"
	if _, err := store.UpdateConfig(ConfigUpdateRequest{RcloneConf: &rcloneConf}); err != nil {
		t.Fatal(err)
	}

	exec := newFakeExecutor()
	var stagedSnapshotCheckErr error
	exec.backupHook = func(args []string) {
		// Inspect staging dir right as restic backup runs!
		stageDir := args[1]
		if _, err := os.Stat(filepath.Join(stageDir, "postgres", "opsdeck.dump")); err != nil {
			stagedSnapshotCheckErr = errors.New("missing postgres/opsdeck.dump in stage dir")
			return
		}
		if _, err := os.Stat(filepath.Join(stageDir, "whanjir_state", "datasets", "data.csv")); err != nil {
			stagedSnapshotCheckErr = errors.New("missing whanjir_state/datasets/data.csv")
			return
		}
		if _, err := os.Stat(filepath.Join(stageDir, "whanjir_state", "datasets", "app.log")); !os.IsNotExist(err) {
			stagedSnapshotCheckErr = errors.New("app.log should have been excluded")
			return
		}
		if _, err := os.Stat(filepath.Join(stageDir, "whanjir_state", "ignored_subdir")); !os.IsNotExist(err) {
			stagedSnapshotCheckErr = errors.New("ignored_subdir should not be staged when AllowedSubdirs is set")
			return
		}
		if _, err := os.Stat(filepath.Join(stageDir, "pr_social", "profiles", "p1", "Cookies")); err != nil {
			stagedSnapshotCheckErr = errors.New("missing pr_social/profiles/p1/Cookies")
			return
		}
		for _, bad := range []string{
			"pr_social/profiles/p1/Cache",
			"pr_social/profiles/p1/Service Worker/CacheStorage",
			"pr_social/profiles/p1/node_modules",
		} {
			if _, err := os.Stat(filepath.Join(stageDir, filepath.FromSlash(bad))); !os.IsNotExist(err) {
				stagedSnapshotCheckErr = errors.New("excluded path present in stage dir: " + bad)
				return
			}
		}
	}

	runner := NewRunner(store, exec)
	var transitions []string
	var maxUploadPct float64
	var finalPct float64
	res, err := runner.RunBackup(context.Background(), RunOptions{
		Runner:   RunnerOppoA58,
		Failover: true,
		BwLimit:  "2M",
		DBDumper: func(_ context.Context, destDir string) ([]string, error) {
			dumpPath := filepath.Join(destDir, "opsdeck.dump")
			if err := os.WriteFile(dumpPath, []byte("PGDMP_VALID_HEADER"), 0600); err != nil {
				return nil, err
			}
			return []string{dumpPath}, nil
		},
		Sources: []StageSource{
			{Name: "whanjir_state", SourceDir: filepath.Join(srcRoot, "whanjir"), AllowedSubdirs: []string{"datasets", "outputs"}},
			{Name: "pr_social", SourceDir: filepath.Join(srcRoot, "pr_social"), AllowedSubdirs: []string{"data", "profiles"}},
		},
		StageBaseDir: stageBase,
		MinFreeBytes: DefaultHPMinFreeBytes,
		DiskFreeCheck: func(string) (uint64, error) {
			return 10 << 30, nil // 10 GiB free
		},
		OnStateChange: func(ps PipelineState) {
			if len(transitions) == 0 || transitions[len(transitions)-1] != ps.State {
				transitions = append(transitions, ps.State)
			}
			if ps.State == StateUploading && ps.ProgressPercent > maxUploadPct {
				maxUploadPct = ps.ProgressPercent
			}
			finalPct = ps.ProgressPercent
		},
	})
	if err != nil {
		t.Fatalf("RunBackup failed: %v", err)
	}
	if stagedSnapshotCheckErr != nil {
		t.Fatalf("staging check failed: %v", stagedSnapshotCheckErr)
	}

	wantTransitions := []string{StateDumpingDB, StateStaging, StateVerifying, StateUploading, StatePruning, StateDone}
	if !slices.Equal(transitions, wantTransitions) {
		t.Fatalf("state transitions = %v, want %v", transitions, wantTransitions)
	}
	if maxUploadPct < 60 || finalPct != 100 {
		t.Fatalf("expected upload progress >= 60%% and final 100%%, got upload=%.1f%% final=%.1f%%", maxUploadPct, finalPct)
	}
	if res.SnapshotID != "abcdef1234567890" || res.SizeBytes != 4096 {
		t.Fatalf("unexpected RunResult: %+v", res)
	}

	// Verify temp staging dir was cleaned up.
	leftovers, err := os.ReadDir(stageBase)
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("expected stageBase to be empty after cleanup, got %d entries", len(leftovers))
	}

	// Verify lock was released and _cluster_state.json was written.
	if _, lockExists := exec.remoteFiles[LockRemotePath(DefaultRootPath)]; lockExists {
		t.Fatalf("expected _backup.lock to be released after run")
	}
	cs, err := runner.ReadClusterState(context.Background())
	if err != nil || cs == nil {
		t.Fatalf("ReadClusterState failed: st=%v err=%v", cs, err)
	}
	if cs.LastRunner != RunnerOppoA58 || !cs.FailoverTag || cs.SnapshotID != "abcdef1234567890" {
		t.Fatalf("unexpected cluster state: %+v", cs)
	}

	// Verify GOGC=20 and --option rclone.args=... were passed to restic backup.
	foundResticBackup := false
	for _, c := range exec.cmds {
		if c.Name == "restic" && len(c.Args) > 0 && c.Args[0] == "backup" {
			foundResticBackup = true
			if !slices.Contains(c.Env, "GOGC=20") {
				t.Fatalf("restic backup missing GOGC=20 env: %v", c.Env)
			}
			if !slices.Contains(c.Args, "rclone.args=serve restic --stdio --bwlimit=2M") {
				t.Fatalf("restic backup missing bwlimit option: %v", c.Args)
			}
			if !slices.Contains(c.Args, "failover") {
				t.Fatalf("restic backup missing failover tag: %v", c.Args)
			}
		}
	}
	if !foundResticBackup {
		t.Fatalf("expected restic backup command to be called")
	}
}

func TestPipelineAbortsOnPGRestoreFailureAndCleansTempDir(t *testing.T) {
	dataDir := t.TempDir()
	stageBase := t.TempDir()

	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	rcloneConf := "[gdrive]\ntype = drive\n"
	if _, err := store.UpdateConfig(ConfigUpdateRequest{RcloneConf: &rcloneConf}); err != nil {
		t.Fatal(err)
	}

	exec := newFakeExecutor()
	exec.pgRestoreErr = errors.New("exit status 1")
	runner := NewRunner(store, exec)

	var transitions []string
	_, err = runner.RunBackup(context.Background(), RunOptions{
		Runner:       RunnerBiznet,
		StageBaseDir: stageBase,
		DBDumper: func(_ context.Context, destDir string) ([]string, error) {
			p := filepath.Join(destDir, "corrupt.dump")
			if err := os.WriteFile(p, []byte("NOT_A_PG_DUMP"), 0600); err != nil {
				return nil, err
			}
			return []string{p}, nil
		},
		OnStateChange: func(ps PipelineState) {
			transitions = append(transitions, ps.State)
		},
	})
	if err == nil || !strings.Contains(err.Error(), "pg_restore --list") {
		t.Fatalf("expected pg_restore --list failure, got: %v", err)
	}

	// MUST abort BEFORE uploading!
	if exec.called("restic", "backup") {
		t.Fatalf("restic backup MUST NOT run when pg_restore --list fails")
	}
	want := []string{StateDumpingDB, StateStaging, StateVerifying, StateFailed}
	if !slices.Equal(transitions, want) {
		t.Fatalf("transitions = %v, want %v", transitions, want)
	}

	// Temp staging directory MUST be cleaned up!
	entries, err := os.ReadDir(stageBase)
	if err != nil || len(entries) != 0 {
		t.Fatalf("expected temp staging dir cleanup on failure, found %d entries", len(entries))
	}

	// Lock MUST be released on failure!
	if _, exists := exec.remoteFiles[LockRemotePath(DefaultRootPath)]; exists {
		t.Fatalf("expected _backup.lock to be released on failure")
	}
}

func TestPipelineAbortsOnEmptyDumpAndInsufficientDisk(t *testing.T) {
	dataDir := t.TempDir()
	stageBase := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	rcloneConf := "[gdrive]\ntype = drive\n"
	if _, err := store.UpdateConfig(ConfigUpdateRequest{RcloneConf: &rcloneConf}); err != nil {
		t.Fatal(err)
	}

	exec := newFakeExecutor()
	runner := NewRunner(store, exec)

	// 1) Insufficient disk space guard
	_, err = runner.RunBackup(context.Background(), RunOptions{
		Runner:       RunnerOppoA58,
		StageBaseDir: stageBase,
		MinFreeBytes: DefaultHPMinFreeBytes,
		DiskFreeCheck: func(string) (uint64, error) {
			return 1 << 30, nil // 1 GiB < 3 GiB
		},
	})
	if !errors.Is(err, ErrInsufficientDisk) {
		t.Fatalf("expected ErrInsufficientDisk, got %v", err)
	}
	if exec.called("restic", "backup") {
		t.Fatalf("restic backup should not run on insufficient disk")
	}

	// 2) Zero-byte dump file rejected before upload
	_, err = runner.RunBackup(context.Background(), RunOptions{
		Runner:       RunnerBiznet,
		StageBaseDir: stageBase,
		DBDumper: func(_ context.Context, destDir string) ([]string, error) {
			p := filepath.Join(destDir, "empty.dump")
			if err := os.WriteFile(p, nil, 0600); err != nil {
				return nil, err
			}
			return []string{p}, nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("expected empty dump error, got %v", err)
	}
	if exec.called("restic", "backup") {
		t.Fatalf("restic backup must not run on 0-byte dump")
	}

	// 3) Truncated MySQL .sql dump (missing completion trailer) rejected before upload
	_, err = runner.RunBackup(context.Background(), RunOptions{
		Runner:       RunnerBiznet,
		StageBaseDir: stageBase,
		DBDumper: func(_ context.Context, destDir string) ([]string, error) {
			mysqlDir := filepath.Join(filepath.Dir(destDir), "mysql")
			if err := os.MkdirAll(mysqlDir, 0700); err != nil {
				return nil, err
			}
			p := filepath.Join(mysqlDir, "webtech-forge-sandbox-mysql-1__sb_1.sql")
			if err := os.WriteFile(p, []byte("CREATE TABLE t (id INT);\n"), 0600); err != nil {
				return nil, err
			}
			return []string{p}, nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "completion trailer") {
		t.Fatalf("expected truncated mysql dump error, got %v", err)
	}
	if exec.called("restic", "backup") {
		t.Fatalf("restic backup must not run on truncated mysql dump")
	}

	// 4) Valid MySQL .sql dump with completion trailer passes verification and runs backup
	_, err = runner.RunBackup(context.Background(), RunOptions{
		Runner:       RunnerBiznet,
		StageBaseDir: stageBase,
		DBDumper: func(_ context.Context, destDir string) ([]string, error) {
			mysqlDir := filepath.Join(filepath.Dir(destDir), "mysql")
			if err := os.MkdirAll(mysqlDir, 0700); err != nil {
				return nil, err
			}
			p := filepath.Join(mysqlDir, "webtech-forge-sandbox-mysql-1__sb_1.sql")
			if err := os.WriteFile(p, []byte("CREATE TABLE t (id INT);\n-- Dump completed on 2026-12-18 22:00:00\n"), 0600); err != nil {
				return nil, err
			}
			return []string{p}, nil
		},
	})
	if err != nil {
		t.Fatalf("expected valid mysql dump to pass, got %v", err)
	}
	if !exec.called("restic", "backup") {
		t.Fatalf("expected restic backup to run after valid mysql dump")
	}
}

func TestShouldFollowerRunAndLockFreshness(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	freshState := &ClusterState{LastSuccessAt: now.Add(-6 * time.Hour).Format(time.RFC3339), LastRunner: RunnerBiznet}
	staleState := &ClusterState{LastSuccessAt: now.Add(-25 * time.Hour).Format(time.RFC3339), LastRunner: RunnerBiznet}
	activeLock := &BackupLock{
		Runner:     RunnerBiznet,
		AcquiredAt: now.Add(-10 * time.Minute).Format(time.RFC3339),
		ExpiresAt:  now.Add(110 * time.Minute).Format(time.RFC3339),
		RunID:      "run1",
	}
	expiredLock := &BackupLock{
		Runner:     RunnerBiznet,
		AcquiredAt: now.Add(-3 * time.Hour).Format(time.RFC3339),
		ExpiresAt:  now.Add(-1 * time.Hour).Format(time.RFC3339),
		RunID:      "run0",
	}

	cases := []struct {
		name           string
		wsConnected    bool
		failoverActive bool
		state          *ClusterState
		lock           *BackupLock
		wantRun        bool
	}{
		{"leader online & no failover", true, false, staleState, nil, false},
		{"disconnected but fresh backup <24h", false, false, freshState, nil, false},
		{"failover active but fresh backup <24h", true, true, freshState, nil, false},
		{"disconnected & stale but active lock", false, false, staleState, activeLock, false},
		{"disconnected & stale & no lock", false, false, staleState, nil, true},
		{"disconnected & nil state & expired lock", false, false, nil, expiredLock, true},
		{"failover active & stale & expired lock", true, true, staleState, expiredLock, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := ShouldFollowerRun(now, tc.wsConnected, tc.failoverActive, tc.state, tc.lock)
			if got != tc.wantRun {
				t.Fatalf("ShouldFollowerRun() = %v (%q), want %v", got, reason, tc.wantRun)
			}
		})
	}

	// Verify Runner.AcquireLock blocks on active lock and succeeds when lock expired.
	store, _ := NewStore(t.TempDir())
	rcloneConf := "[gdrive]\ntype = drive\n"
	_, _ = store.UpdateConfig(ConfigUpdateRequest{RcloneConf: &rcloneConf})
	exec := newFakeExecutor()
	runner := NewRunner(store, exec)
	runner.now = func() time.Time { return now }

	rawActive, _ := json.Marshal(activeLock)
	exec.remoteFiles[LockRemotePath(DefaultRootPath)] = rawActive
	if _, err := runner.AcquireLock(context.Background(), RunnerOppoA58, DefaultLockTTL); !errors.Is(err, ErrLockHeld) {
		t.Fatalf("expected ErrLockHeld for active lock, got %v", err)
	}

	rawExpired, _ := json.Marshal(expiredLock)
	exec.remoteFiles[LockRemotePath(DefaultRootPath)] = rawExpired
	newLock, err := runner.AcquireLock(context.Background(), RunnerOppoA58, DefaultLockTTL)
	if err != nil || newLock.Runner != RunnerOppoA58 {
		t.Fatalf("expected AcquireLock to steal expired lock, got lock=%+v err=%v", newLock, err)
	}
}

func TestSLADetectionAndManagerOperations(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	exec := newFakeExecutor()
	exec.snapshotsOut = `[
		{"id":"aaaa1111bbbb2222","short_id":"aaaa1111","time":"2026-12-17T03:00:00Z","hostname":"opsdeck-cluster","tags":["runner:biznet"],"paths":["/tmp/s1"]},
		{"id":"cccc3333dddd4444","short_id":"cccc3333","time":"2026-12-18T03:00:00Z","hostname":"opsdeck-cluster","tags":["runner:oppo-a58","failover"],"paths":["/tmp/s2"]}
	]`

	var alerts []string
	mgr, err := NewManager(ManagerConfig{
		DataDir:    t.TempDir(),
		RunnerName: RunnerBiznet,
		Executor:   exec,
		Now:        func() time.Time { return now },
		LookPath:   func(string) (string, error) { return "/usr/bin/tool", nil },
		OnAlert: func(id, severity, title, detail string) {
			alerts = append(alerts, id+":"+severity)
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	rcloneConf := "[gdrive]\ntype = drive\n"
	enabled := true
	if _, err := mgr.UpdateConfig(ConfigUpdateRequest{Enabled: &enabled, RcloneConf: &rcloneConf}); err != nil {
		t.Fatal(err)
	}

	// 1a) SLA check right after enabling with no backup yet -> NOT overdue (grace window)
	overdue, hours := mgr.CheckSLA(now)
	if overdue || hours != nil {
		t.Fatalf("expected overdue=false, hours=nil right after enabling with no backups; got %v, %v", overdue, hours)
	}

	// 1b) SLA check >36h after enabling with still no backup -> overdue = true, hoursSince = nil
	overdue, hours = mgr.CheckSLA(now.Add(37 * time.Hour))
	if !overdue || hours != nil {
		t.Fatalf("expected overdue=true, hours=nil 37h after enabling with no backups; got %v, %v", overdue, hours)
	}

	// 2) SLA check with backup 30h ago -> NOT overdue
	cs30, _ := json.Marshal(&ClusterState{LastSuccessAt: now.Add(-30 * time.Hour).Format(time.RFC3339)})
	exec.remoteFiles[ClusterStateRemotePath(DefaultRootPath)] = cs30
	_, _ = mgr.ReadClusterState(context.Background())
	overdue, hours = mgr.CheckSLA(now)
	if overdue || hours == nil || *hours != 30 {
		t.Fatalf("expected overdue=false, hours=30; got %v, %v", overdue, hours)
	}

	// 3) SLA check with backup 37h ago -> OVERDUE (>36h)
	cs37, _ := json.Marshal(&ClusterState{LastSuccessAt: now.Add(-37 * time.Hour).Format(time.RFC3339)})
	exec.remoteFiles[ClusterStateRemotePath(DefaultRootPath)] = cs37
	_, _ = mgr.ReadClusterState(context.Background())
	overdue, hours = mgr.CheckSLA(now)
	if !overdue || hours == nil || *hours != 37 {
		t.Fatalf("expected overdue=true, hours=37; got %v, %v", overdue, hours)
	}

	// 4) TestConnection & InitRepo (first time + idempotent second time)
	testRes, err := mgr.TestConnection(context.Background())
	if err != nil || !testRes.OK {
		t.Fatalf("TestConnection failed: %+v %v", testRes, err)
	}
	init1, err := mgr.InitRepo(context.Background())
	if err != nil || !init1.OK || init1.AlreadyInitialized {
		t.Fatalf("first InitRepo unexpected: %+v %v", init1, err)
	}
	init2, err := mgr.InitRepo(context.Background())
	if err != nil || !init2.OK || !init2.AlreadyInitialized {
		t.Fatalf("second InitRepo should report AlreadyInitialized=true: %+v %v", init2, err)
	}

	// 5) ListSnapshots sorting & filtering
	allSnaps, err := mgr.ListSnapshots(context.Background(), SnapshotFilter{})
	if err != nil || len(allSnaps) != 2 {
		t.Fatalf("ListSnapshots all failed: len=%d err=%v", len(allSnaps), err)
	}
	if allSnaps[0].ShortID != "cccc3333" || !allSnaps[0].Failover || allSnaps[0].Runner != RunnerOppoA58 {
		t.Fatalf("expected newest snapshot first with runner=oppo-a58 & failover=true: %+v", allSnaps[0])
	}
	biznetSnaps, err := mgr.ListSnapshots(context.Background(), SnapshotFilter{Runner: RunnerBiznet})
	if err != nil || len(biznetSnaps) != 1 || biznetSnaps[0].ShortID != "aaaa1111" {
		t.Fatalf("filtered biznet snapshots unexpected: %+v %v", biznetSnaps, err)
	}
	limitedSnaps, err := mgr.ListSnapshots(context.Background(), SnapshotFilter{Limit: 1})
	if err != nil || len(limitedSnaps) != 1 {
		t.Fatalf("limited snapshots unexpected: %+v %v", limitedSnaps, err)
	}

	// 6) VerifyIntegrity OK & failure alert
	vres, err := mgr.VerifyIntegrity(context.Background())
	if err != nil || !vres.OK {
		t.Fatalf("VerifyIntegrity ok failed: %+v %v", vres, err)
	}
	exec.verifyErr = errors.New("exit 1")
	vresFail, err := mgr.VerifyIntegrity(context.Background())
	if err == nil || vresFail.OK {
		t.Fatalf("expected VerifyIntegrity failure")
	}
	if !slices.Contains(alerts, "backup-verify-failed:critical") {
		t.Fatalf("expected backup-verify-failed alert, got %v", alerts)
	}

	// 7) PruneNow
	pres, err := mgr.PruneNow(context.Background())
	if err != nil || !pres.OK {
		t.Fatalf("PruneNow failed: %+v %v", pres, err)
	}
}
