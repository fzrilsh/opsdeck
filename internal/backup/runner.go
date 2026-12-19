package backup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// CmdExecutor abstracts external command execution (restic, rclone, pg_restore)
// so unit tests can inject mocks without touching Google Drive.
type CmdExecutor interface {
	Run(ctx context.Context, env []string, name string, args ...string) (stdout, stderr []byte, err error)
}

// StdinCmdExecutor is an optional extension of CmdExecutor supporting stdin piping
// (used by `rclone rcat`). ExecCmdExecutor implements both interfaces.
type StdinCmdExecutor interface {
	CmdExecutor
	RunWithStdin(ctx context.Context, env []string, stdin []byte, name string, args ...string) (stdout, stderr []byte, err error)
}

// StreamingCmdExecutor is an optional extension of CmdExecutor supporting live
// line-by-line stdout callbacks (used to stream `restic backup --json` progress).
type StreamingCmdExecutor interface {
	CmdExecutor
	RunStreaming(ctx context.Context, env []string, onStdoutLine func(line []byte), name string, args ...string) (stdout, stderr []byte, err error)
}

// ExecCmdExecutor is the production CmdExecutor backed by os/exec.
type ExecCmdExecutor struct{}

// Run executes an external command without stdin.
func (ExecCmdExecutor) Run(ctx context.Context, env []string, name string, args ...string) ([]byte, []byte, error) {
	return (ExecCmdExecutor{}).RunWithStdin(ctx, env, nil, name, args...)
}

// RunWithStdin executes an external command with optional stdin bytes.
func (ExecCmdExecutor) RunWithStdin(ctx context.Context, env []string, stdin []byte, name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if len(env) > 0 {
		cmd.Env = mergeEnv(os.Environ(), env)
	}
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// RunStreaming executes an external command and invokes onStdoutLine for each line written to stdout.
func (ExecCmdExecutor) RunStreaming(ctx context.Context, env []string, onStdoutLine func(line []byte), name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if len(env) > 0 {
		cmd.Env = mergeEnv(os.Environ(), env)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}

	var stdout bytes.Buffer
	scanner := bufio.NewScanner(stdoutPipe)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		stdout.Write(line)
		stdout.WriteByte('\n')
		if onStdoutLine != nil {
			cp := append([]byte(nil), line...)
			onStdoutLine(cp)
		}
	}
	scanErr := scanner.Err()
	waitErr := cmd.Wait()
	if waitErr != nil {
		return stdout.Bytes(), stderr.Bytes(), waitErr
	}
	if scanErr != nil {
		return stdout.Bytes(), stderr.Bytes(), scanErr
	}
	return stdout.Bytes(), stderr.Bytes(), nil
}

func mergeEnv(base, overrides []string) []string {
	idx := make(map[string]int, len(base))
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			idx[k] = len(out)
		}
		out = append(out, kv)
	}
	for _, kv := range overrides {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			if pos, exists := idx[k]; exists {
				out[pos] = kv
				continue
			}
			idx[k] = len(out)
		}
		out = append(out, kv)
	}
	return out
}

// DBDumper dumps PostgreSQL databases into destDir as `*.dump` files (`pg_dump -Fc`)
// and returns the list of created dump file paths.
type DBDumper func(ctx context.Context, destDir string) ([]string, error)

// StageSource describes a host directory to include in the atomic backup staging directory.
type StageSource struct {
	Name           string   // subdirectory name inside staging dir
	SourceDir      string   // host directory path
	AllowedSubdirs []string // optional whitelist of subdirectories within SourceDir; empty = entire SourceDir
}

// DiskFreeFunc returns available free bytes on the filesystem containing path.
type DiskFreeFunc func(path string) (uint64, error)

// DefaultDiskFreeBytes checks available filesystem bytes via syscall.Statfs (darwin/linux/android).
func DefaultDiskFreeBytes(target string) (uint64, error) {
	var st syscall.Statfs_t
	checkPath := target
	if checkPath == "" {
		checkPath = os.TempDir()
	}
	if err := syscall.Statfs(checkPath, &st); err != nil {
		parent := filepath.Dir(checkPath)
		if perr := syscall.Statfs(parent, &st); perr != nil {
			return 0, fmt.Errorf("statfs %q: %w", checkPath, err)
		}
	}
	if st.Bsize <= 0 {
		return 0, fmt.Errorf("statfs %q returned invalid block size %d", checkPath, st.Bsize)
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

// ShouldExcludePath evaluates a forward-slash relative path against centralized exclude patterns.
func ShouldExcludePath(relSlash string, excludes []string) bool {
	norm := strings.TrimPrefix(filepath.ToSlash(relSlash), "./")
	norm = strings.TrimPrefix(norm, "/")
	if norm == "" || norm == "." {
		return false
	}
	segments := strings.Split(norm, "/")
	base := segments[len(segments)-1]

	for _, rawPat := range excludes {
		pat := strings.TrimSpace(rawPat)
		if pat == "" {
			continue
		}
		pat = strings.ReplaceAll(pat, "\\", "/")
		pat = strings.TrimPrefix(pat, "./")
		pat = strings.TrimPrefix(pat, "/")
		if pat == "" {
			continue
		}

		isDirPat := strings.HasSuffix(pat, "/")
		cleanPat := strings.TrimSuffix(pat, "/")
		if cleanPat == "" {
			continue
		}

		if strings.Contains(cleanPat, "/") {
			// Multi-segment pattern (e.g. "Service Worker/CacheStorage/" or "foo/*.log")
			if norm == cleanPat || strings.HasPrefix(norm, cleanPat+"/") {
				return true
			}
			if strings.Contains(norm, "/"+cleanPat+"/") || strings.HasSuffix(norm, "/"+cleanPat) {
				return true
			}
			if ok, _ := path.Match(cleanPat, norm); ok {
				return true
			}
			// Check trailing sub-paths so "a/Service Worker/CacheStorage/file" matches "Service Worker/CacheStorage"
			for i := 1; i < len(segments); i++ {
				sub := strings.Join(segments[i:], "/")
				if sub == cleanPat || strings.HasPrefix(sub, cleanPat+"/") {
					return true
				}
				if ok, _ := path.Match(cleanPat, sub); ok {
					return true
				}
			}
			continue
		}

		// Single-segment pattern (e.g. "Cache/", "node_modules/", "*.log")
		if isDirPat {
			for _, seg := range segments {
				if seg == cleanPat {
					return true
				}
				if ok, _ := path.Match(cleanPat, seg); ok {
					return true
				}
			}
			continue
		}

		if ok, _ := path.Match(cleanPat, base); ok {
			return true
		}
		for _, seg := range segments {
			if ok, _ := path.Match(cleanPat, seg); ok {
				return true
			}
		}
	}
	return false
}

// IsLockActive reports whether lock is non-nil and not yet expired at now.
func IsLockActive(lock *BackupLock, now time.Time) bool {
	if lock == nil || strings.TrimSpace(lock.ExpiresAt) == "" {
		return false
	}
	exp, err := time.Parse(time.RFC3339, lock.ExpiresAt)
	if err != nil {
		return false
	}
	return now.Before(exp)
}

// ShouldFollowerRun determines whether the OPPO A58 follower may start an automatic backup.
// It returns true ONLY if:
//  1. (!wsConnected || failoverActive)
//  2. (state == nil || state.LastSuccessAt is missing or older than 24h)
//  3. (lock == nil || lock is expired)
func ShouldFollowerRun(now time.Time, wsConnected bool, failoverActive bool, state *ClusterState, lock *BackupLock) (bool, string) {
	if wsConnected && !failoverActive {
		return false, "leader connected and failover inactive"
	}

	if state != nil && strings.TrimSpace(state.LastSuccessAt) != "" {
		if lastOK, err := time.Parse(time.RFC3339, state.LastSuccessAt); err == nil {
			if now.Sub(lastOK) < DefaultFollowerStaleWindow {
				return false, fmt.Sprintf("recent cluster backup at %s (<24h ago)", state.LastSuccessAt)
			}
		}
	}

	if IsLockActive(lock, now) {
		return false, fmt.Sprintf("active backup lock held by %s until %s", lock.Runner, lock.ExpiresAt)
	}

	if failoverActive {
		return true, "failover active, last backup >24h old, and no active lock"
	}
	return true, "leader disconnected, last backup >24h old, and no active lock"
}

// CheckClusterSLA evaluates the 36-hour dead-man's switch against ClusterState.
// When scheduled backups were recently enabled and no snapshot has completed yet,
// a 36-hour grace window applies from enabledAt so new setups show "Awaiting First Snapshot"
// instead of immediately alerting as overdue.
func CheckClusterSLA(now time.Time, enabled bool, enabledAt string, state *ClusterState) (overdue bool, hoursSince *float64) {
	if state != nil && strings.TrimSpace(state.LastSuccessAt) != "" {
		if lastOK, err := time.Parse(time.RFC3339, state.LastSuccessAt); err == nil {
			h := now.Sub(lastOK).Hours()
			if h < 0 {
				h = 0
			}
			rounded := math.Round(h*100) / 100
			return enabled && rounded > DefaultSLAHours, &rounded
		}
	}
	if !enabled {
		return false, nil
	}
	if strings.TrimSpace(enabledAt) != "" {
		if enTime, err := time.Parse(time.RFC3339, enabledAt); err == nil {
			return now.Sub(enTime).Hours() > DefaultSLAHours, nil
		}
	}
	return false, nil
}

// RunOptions configures a single atomic batch backup run.
type RunOptions struct {
	Runner        string
	Failover      bool
	DBDumper      DBDumper
	Sources       []StageSource
	StageBaseDir  string
	MinFreeBytes  uint64
	BwLimit       string
	LockTTL       time.Duration
	SkipLock      bool
	DiskFreeCheck DiskFreeFunc
	OnStateChange func(PipelineState)
}

// RunResult summarizes a completed backup run.
type RunResult struct {
	SnapshotID string
	SizeBytes  int64
	Runner     string
	Failover   bool
	FinishedAt time.Time
}

// Runner executes restic and rclone operations against the configured Google Drive backup root.
type Runner struct {
	store *Store
	exec  CmdExecutor
	now   func() time.Time
}

// NewRunner creates a Runner backed by store and exec (defaults to ExecCmdExecutor).
func NewRunner(store *Store, exec CmdExecutor) *Runner {
	if exec == nil {
		exec = ExecCmdExecutor{}
	}
	return &Runner{
		store: store,
		exec:  exec,
		now:   time.Now,
	}
}

func (r *Runner) runWithStdin(ctx context.Context, env []string, stdin []byte, name string, args ...string) ([]byte, []byte, error) {
	if se, ok := r.exec.(StdinCmdExecutor); ok {
		return se.RunWithStdin(ctx, env, stdin, name, args...)
	}
	return r.exec.Run(ctx, env, name, args...)
}

func (r *Runner) runStreaming(ctx context.Context, env []string, onStdoutLine func(line []byte), name string, args ...string) ([]byte, []byte, error) {
	if se, ok := r.exec.(StreamingCmdExecutor); ok {
		return se.RunStreaming(ctx, env, onStdoutLine, name, args...)
	}
	stdout, stderr, err := r.exec.Run(ctx, env, name, args...)
	if onStdoutLine != nil && len(stdout) > 0 {
		for _, line := range bytes.Split(stdout, []byte{'\n'}) {
			if len(bytes.TrimSpace(line)) > 0 {
				onStdoutLine(line)
			}
		}
	}
	return stdout, stderr, err
}

func (r *Runner) rcloneEnv() []string {
	return []string{
		"RCLONE_CONFIG=" + r.store.RcloneConfigPath(),
	}
}

func (r *Runner) resticEnv(rootPath string) ([]string, error) {
	pw, err := r.store.ResticPassword()
	if err != nil {
		return nil, err
	}
	return []string{
		"GOGC=20",
		"RESTIC_REPOSITORY=" + RepoURL(rootPath),
		"RESTIC_PASSWORD=" + pw,
		"RCLONE_CONFIG=" + r.store.RcloneConfigPath(),
	}, nil
}

func (r *Runner) requireConfigured() (BackupConfig, error) {
	cfg := r.store.Config()
	if err := ValidateConfig(cfg); err != nil {
		return BackupConfig{}, err
	}
	if !r.store.HasRcloneConfig() {
		return BackupConfig{}, ErrRcloneNotConfigured
	}
	return cfg, nil
}

func resticBwLimitArgs(bwLimit string) []string {
	bw := strings.TrimSpace(bwLimit)
	if bw == "" || strings.EqualFold(bw, "off") || bw == "0" {
		return nil
	}
	return []string{"--option", fmt.Sprintf("rclone.args=serve restic --stdio --bwlimit=%s", bw)}
}

func isRemoteNotFound(err error, stderr []byte) bool {
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	combined := strings.ToLower(string(stderr))
	if err != nil {
		combined += " " + strings.ToLower(err.Error())
	}
	return strings.Contains(combined, "not found") ||
		strings.Contains(combined, "doesn't exist") ||
		strings.Contains(combined, "no such file")
}

func isRepoNotInitialized(err error, stderr []byte) bool {
	combined := strings.ToLower(string(stderr))
	if err != nil {
		combined += " " + strings.ToLower(err.Error())
	}
	return strings.Contains(combined, "repository does not exist") ||
		strings.Contains(combined, "is there a repository at the following location") ||
		strings.Contains(combined, "<config/> does not exist")
}

// ReadLock reads <rootPath>/_backup.lock via rclone cat. Returns (nil, nil) if absent.
func (r *Runner) ReadLock(ctx context.Context) (*BackupLock, error) {
	cfg, err := r.requireConfigured()
	if err != nil {
		return nil, err
	}
	stdout, stderr, err := r.exec.Run(ctx, r.rcloneEnv(), "rclone", "cat", LockRemotePath(cfg.RootPath))
	if err != nil {
		if isRemoteNotFound(err, stderr) {
			return nil, nil
		}
		return nil, fmt.Errorf("read remote backup lock: %s", formatCmdErr(err, stderr))
	}
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		return nil, nil
	}
	var lock BackupLock
	if err := json.Unmarshal(trimmed, &lock); err != nil {
		return nil, fmt.Errorf("parse remote backup lock: %w", err)
	}
	return &lock, nil
}

// AcquireLock acquires <rootPath>/_backup.lock if absent or expired.
func (r *Runner) AcquireLock(ctx context.Context, runnerName string, ttl time.Duration) (*BackupLock, error) {
	cfg, err := r.requireConfigured()
	if err != nil {
		return nil, err
	}
	if ttl <= 0 {
		ttl = DefaultLockTTL
	}
	now := r.now().UTC()
	existing, err := r.ReadLock(ctx)
	if err != nil {
		return nil, err
	}
	if IsLockActive(existing, now) {
		return nil, fmt.Errorf("%w: held by %s until %s", ErrLockHeld, existing.Runner, existing.ExpiresAt)
	}

	runID := randomRunID()
	lock := &BackupLock{
		Runner:     runnerName,
		AcquiredAt: now.Format(time.RFC3339),
		ExpiresAt:  now.Add(ttl).Format(time.RFC3339),
		RunID:      runID,
	}
	payload, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return nil, err
	}
	payload = append(payload, '\n')
	_, stderr, err := r.runWithStdin(ctx, r.rcloneEnv(), payload, "rclone", "rcat", LockRemotePath(cfg.RootPath))
	if err != nil {
		return nil, fmt.Errorf("acquire remote backup lock: %s", formatCmdErr(err, stderr))
	}
	return lock, nil
}

// ReleaseLock deletes <rootPath>/_backup.lock via rclone deletefile.
func (r *Runner) ReleaseLock(ctx context.Context) error {
	cfg, err := r.requireConfigured()
	if err != nil {
		return err
	}
	_, stderr, err := r.exec.Run(ctx, r.rcloneEnv(), "rclone", "deletefile", LockRemotePath(cfg.RootPath))
	if err != nil && !isRemoteNotFound(err, stderr) {
		return fmt.Errorf("release remote backup lock: %s", formatCmdErr(err, stderr))
	}
	return nil
}

// ReadClusterState reads <rootPath>/_cluster_state.json via rclone cat. Returns (nil, nil) if absent.
func (r *Runner) ReadClusterState(ctx context.Context) (*ClusterState, error) {
	cfg, err := r.requireConfigured()
	if err != nil {
		if errors.Is(err, ErrRcloneNotConfigured) {
			return nil, nil
		}
		return nil, err
	}
	stdout, stderr, err := r.exec.Run(ctx, r.rcloneEnv(), "rclone", "cat", ClusterStateRemotePath(cfg.RootPath))
	if err != nil {
		if isRemoteNotFound(err, stderr) {
			return nil, nil
		}
		return nil, fmt.Errorf("read cluster state: %s", formatCmdErr(err, stderr))
	}
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 {
		return nil, nil
	}
	var state ClusterState
	if err := json.Unmarshal(trimmed, &state); err != nil {
		return nil, fmt.Errorf("parse cluster state: %w", err)
	}
	return &state, nil
}

// WriteClusterState writes <rootPath>/_cluster_state.json via rclone rcat.
func (r *Runner) WriteClusterState(ctx context.Context, state *ClusterState) error {
	cfg, err := r.requireConfigured()
	if err != nil {
		return err
	}
	payload, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	_, stderr, err := r.runWithStdin(ctx, r.rcloneEnv(), payload, "rclone", "rcat", ClusterStateRemotePath(cfg.RootPath))
	if err != nil {
		return fmt.Errorf("write cluster state: %s", formatCmdErr(err, stderr))
	}
	return nil
}

// TestConnection verifies that rclone can access the configured remote.
func (r *Runner) TestConnection(ctx context.Context) (TestResult, error) {
	cfg, err := r.requireConfigured()
	if err != nil {
		return TestResult{OK: false, Message: err.Error()}, err
	}
	remote := RemoteName(cfg.RootPath)
	_, stderr, err := r.exec.Run(ctx, r.rcloneEnv(), "rclone", "lsf", "--max-depth", "1", remote+":")
	if err != nil {
		msg := fmt.Sprintf("Failed to connect to %s: %s", remote+":", formatCmdErr(err, stderr))
		return TestResult{OK: false, Message: msg}, fmt.Errorf("%s", msg)
	}
	return TestResult{
		OK:      true,
		Message: fmt.Sprintf("Connected to remote %q (%s)", remote, cfg.RootPath),
	}, nil
}

// InitRepo initializes the restic repository at RepoURL(rootPath) if not already initialized.
func (r *Runner) InitRepo(ctx context.Context) (InitResult, error) {
	cfg, err := r.requireConfigured()
	if err != nil {
		return InitResult{OK: false, Message: err.Error()}, err
	}
	env, err := r.resticEnv(cfg.RootPath)
	if err != nil {
		return InitResult{OK: false, Message: err.Error()}, err
	}

	// Probe existing repo first so repeated init calls are idempotent.
	if _, _, probeErr := r.exec.Run(ctx, env, "restic", "cat", "config", "--no-lock"); probeErr == nil {
		return InitResult{
			OK:                 true,
			AlreadyInitialized: true,
			Message:            fmt.Sprintf("Restic repository already initialized at %s", RepoURL(cfg.RootPath)),
		}, nil
	}

	stdout, stderr, err := r.exec.Run(ctx, env, "restic", "init")
	if err != nil {
		combined := strings.ToLower(string(stderr) + " " + string(stdout))
		if strings.Contains(combined, "already initialized") || strings.Contains(combined, "config file already exists") {
			return InitResult{
				OK:                 true,
				AlreadyInitialized: true,
				Message:            fmt.Sprintf("Restic repository already initialized at %s", RepoURL(cfg.RootPath)),
			}, nil
		}
		msg := fmt.Sprintf("restic init failed: %s", formatCmdErr(err, stderr))
		return InitResult{OK: false, Message: msg}, fmt.Errorf("%s", msg)
	}
	return InitResult{
		OK:      true,
		Message: fmt.Sprintf("Initialized restic repository at %s", RepoURL(cfg.RootPath)),
	}, nil
}

// RunBackup executes the atomic batch backup pipeline:
// idle -> dumping_db -> staging -> verifying -> uploading -> pruning -> done/failed
// Always cleans up the temporary staging directory via defer os.RemoveAll(tempStageDir).
func (r *Runner) RunBackup(ctx context.Context, opts RunOptions) (RunResult, error) {
	runnerName := strings.TrimSpace(opts.Runner)
	if runnerName == "" {
		runnerName = RunnerBiznet
	}
	startedAt := r.now().UTC()
	state := PipelineState{
		Running:   true,
		State:     StateIdle,
		Runner:    runnerName,
		StartedAt: startedAt.Format(time.RFC3339),
	}
	emit := func(st string, msg string, errStr string, running bool) {
		state.State = st
		state.Message = msg
		state.Error = errStr
		state.Running = running
		if !running {
			state.FinishedAt = r.now().UTC().Format(time.RFC3339)
		}
		if opts.OnStateChange != nil {
			opts.OnStateChange(state)
		}
	}
	fail := func(err error) (RunResult, error) {
		emit(StateFailed, "Backup failed", err.Error(), false)
		return RunResult{}, err
	}

	cfg, err := r.requireConfigured()
	if err != nil {
		return fail(err)
	}
	env, err := r.resticEnv(cfg.RootPath)
	if err != nil {
		return fail(err)
	}

	stageBase := opts.StageBaseDir
	if stageBase == "" {
		stageBase = os.TempDir()
	}

	// Resource guard: verify sufficient free disk space before creating temp staging dir.
	if opts.MinFreeBytes > 0 {
		checkFn := opts.DiskFreeCheck
		if checkFn == nil {
			checkFn = DefaultDiskFreeBytes
		}
		avail, derr := checkFn(stageBase)
		if derr != nil {
			return fail(fmt.Errorf("check free disk space: %w", derr))
		}
		if avail < opts.MinFreeBytes {
			return fail(fmt.Errorf("%w: %d bytes available on %s, minimum %d bytes required", ErrInsufficientDisk, avail, stageBase, opts.MinFreeBytes))
		}
	}

	// Distributed lock (_backup.lock, TTL 2h).
	lockAcquired := false
	if !opts.SkipLock {
		ttl := opts.LockTTL
		if ttl <= 0 {
			ttl = DefaultLockTTL
		}
		if _, lerr := r.AcquireLock(ctx, runnerName, ttl); lerr != nil {
			return fail(lerr)
		}
		lockAcquired = true
		defer func() {
			if lockAcquired {
				relCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				_ = r.ReleaseLock(relCtx)
			}
		}()
	}

	// Create atomic temp staging directory and guarantee cleanup on every exit path.
	if err := os.MkdirAll(stageBase, 0700); err != nil {
		return fail(fmt.Errorf("create staging base dir: %w", err))
	}
	tempStageDir, err := os.MkdirTemp(stageBase, "opsdeck-backup-*")
	if err != nil {
		return fail(fmt.Errorf("create temp staging dir: %w", err))
	}
	defer os.RemoveAll(tempStageDir)

	// Step 1: dumping_db
	state.ProgressPercent = 5
	emit(StateDumpingDB, "Dumping PostgreSQL and MySQL databases", "", true)
	pgDir := filepath.Join(tempStageDir, "postgres")
	if err := os.MkdirAll(pgDir, 0700); err != nil {
		return fail(fmt.Errorf("create postgres staging dir: %w", err))
	}
	var dumpedFiles []string
	if opts.DBDumper != nil {
		dumpedFiles, err = opts.DBDumper(ctx, pgDir)
		if err != nil {
			return fail(fmt.Errorf("database dump failed: %w", err))
		}
	}

	// Step 2: staging
	state.ProgressPercent = 10
	emit(StateStaging, "Staging application and infrastructure data", "", true)
	totalSources := len(opts.Sources)
	for i, src := range opts.Sources {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		if totalSources > 0 {
			state.ProgressPercent = math.Round((10+15*float64(i)/float64(totalSources))*10) / 10
			emit(StateStaging, fmt.Sprintf("Staging %s (%d/%d)", src.Name, i+1, totalSources), "", true)
		}
		if err := stageSourceDir(src, tempStageDir, cfg.Excludes); err != nil {
			return fail(fmt.Errorf("stage %q: %w", src.Name, err))
		}
	}

	// Step 3: verifying — mandatory pg_restore --list (PostgreSQL) & trailer check (MySQL) + non-zero size check
	state.ProgressPercent = 28
	emit(StateVerifying, "Verifying database dump integrity", "", true)
	if err := r.verifyDumpFiles(ctx, pgDir, dumpedFiles); err != nil {
		return fail(err)
	}

	// Step 4: uploading
	state.ProgressPercent = 30
	emit(StateUploading, "Uploading encrypted snapshot to Google Drive", "", true)
	backupArgs := []string{
		"backup", tempStageDir,
		"--retry-lock", "2m",
		"--host", DefaultResticHost,
		"--tag", "runner:" + runnerName,
	}
	if opts.Failover {
		backupArgs = append(backupArgs, "--tag", "failover")
	}
	backupArgs = append(backupArgs, resticBwLimitArgs(opts.BwLimit)...)
	backupArgs = append(backupArgs, "--json")

	uploadEnv := append(append([]string(nil), env...), "RESTIC_PROGRESS_FPS=1")
	stdout, stderr, err := r.runStreaming(ctx, uploadEnv, func(line []byte) {
		msg, ok := parseResticStatusLine(line)
		if !ok {
			return
		}
		pct := msg.PercentDone
		if pct < 0 {
			pct = 0
		}
		if pct > 1 {
			pct = 1
		}
		state.ProgressPercent = math.Round((30+pct*62)*10) / 10
		state.BytesDone = msg.BytesDone
		state.BytesTotal = msg.TotalBytes
		state.FilesDone = msg.FilesDone
		state.FilesTotal = msg.TotalFiles
		state.SecondsRemaining = msg.SecondsRemaining
		emit(StateUploading, fmt.Sprintf("Uploading encrypted snapshot to Google Drive (%.0f%%)", pct*100), "", true)
	}, "restic", backupArgs...)
	if err != nil {
		return fail(fmt.Errorf("restic backup failed: %s", formatCmdErr(err, stderr)))
	}
	snapshotID, sizeBytes := parseResticBackupSummary(stdout)

	// Step 5: pruning
	state.ProgressPercent = 95
	state.SecondsRemaining = 0
	emit(StatePruning, "Applying retention policy and updating cluster state", "", true)
	forgetArgs := []string{
		"forget",
		"--retry-lock", "2m",
		"--group-by", "host",
		"--keep-daily", strconv.Itoa(cfg.Retention.KeepDaily),
		"--keep-weekly", strconv.Itoa(cfg.Retention.KeepWeekly),
		"--keep-monthly", strconv.Itoa(cfg.Retention.KeepMonthly),
		"--prune",
	}
	forgetArgs = append(forgetArgs, resticBwLimitArgs(opts.BwLimit)...)
	if _, fStderr, ferr := r.exec.Run(ctx, env, "restic", forgetArgs...); ferr != nil {
		return fail(fmt.Errorf("restic forget --prune failed: %s", formatCmdErr(ferr, fStderr)))
	}

	// Preserve previous verification fields when updating _cluster_state.json.
	prevState, _ := r.ReadClusterState(ctx)
	finishedAt := r.now().UTC()
	fp, _ := r.store.KeyFingerprint()
	nextState := &ClusterState{
		LastSuccessAt:  finishedAt.Format(time.RFC3339),
		LastRunner:     runnerName,
		SnapshotID:     snapshotID,
		SizeBytes:      sizeBytes,
		KeyFingerprint: fp,
		FailoverTag:    opts.Failover,
	}
	if prevState != nil {
		nextState.LastVerifyAt = prevState.LastVerifyAt
		nextState.LastVerifyOk = prevState.LastVerifyOk
		nextState.LastVerifyError = prevState.LastVerifyError
	}
	if err := r.WriteClusterState(ctx, nextState); err != nil {
		return fail(fmt.Errorf("update _cluster_state.json: %w", err))
	}

	state.ProgressPercent = 100
	state.SecondsRemaining = 0
	emit(StateDone, "Offsite backup completed successfully", "", false)
	return RunResult{
		SnapshotID: snapshotID,
		SizeBytes:  sizeBytes,
		Runner:     runnerName,
		Failover:   opts.Failover,
		FinishedAt: finishedAt,
	}, nil
}

func (r *Runner) verifyDumpFiles(ctx context.Context, pgDir string, returned []string) error {
	seen := make(map[string]struct{})
	candidates := make([]string, 0, len(returned))

	addPath := func(p string) {
		if strings.TrimSpace(p) == "" {
			return
		}
		clean := filepath.Clean(p)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		candidates = append(candidates, clean)
	}

	for _, p := range returned {
		addPath(p)
	}
	if entries, err := os.ReadDir(pgDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			if strings.HasSuffix(strings.ToLower(entry.Name()), ".dump") {
				addPath(filepath.Join(pgDir, entry.Name()))
			}
		}
	}
	mysqlDir := filepath.Join(filepath.Dir(pgDir), "mysql")
	if entries, err := os.ReadDir(mysqlDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			if strings.HasSuffix(strings.ToLower(entry.Name()), ".sql") {
				addPath(filepath.Join(mysqlDir, entry.Name()))
			}
		}
	}
	sort.Strings(candidates)

	for _, dumpPath := range candidates {
		fi, err := os.Stat(dumpPath)
		if err != nil {
			return fmt.Errorf("verify dump %s: %w", filepath.Base(dumpPath), err)
		}
		if fi.IsDir() {
			return fmt.Errorf("verify dump %s: path is a directory", filepath.Base(dumpPath))
		}
		if fi.Size() <= 0 {
			return fmt.Errorf("verify dump %s: dump file is empty (0 bytes)", filepath.Base(dumpPath))
		}
		lowerName := strings.ToLower(dumpPath)
		if strings.HasSuffix(lowerName, ".sql") {
			if err := verifyMySQLDumpTrailer(dumpPath, fi.Size()); err != nil {
				return err
			}
			continue
		}
		_, stderr, err := r.exec.Run(ctx, nil, "pg_restore", "--list", dumpPath)
		if err != nil {
			return fmt.Errorf("pg_restore --list failed for %s: %s", filepath.Base(dumpPath), formatCmdErr(err, stderr))
		}
	}
	return nil
}

func verifyMySQLDumpTrailer(dumpPath string, size int64) error {
	f, err := os.Open(dumpPath)
	if err != nil {
		return fmt.Errorf("verify sql dump %s: %w", filepath.Base(dumpPath), err)
	}
	defer f.Close()

	const tailWindow int64 = 4096
	offset := int64(0)
	if size > tailWindow {
		offset = size - tailWindow
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return fmt.Errorf("verify sql dump %s: %w", filepath.Base(dumpPath), err)
	}
	tail, err := io.ReadAll(io.LimitReader(f, tailWindow))
	if err != nil {
		return fmt.Errorf("verify sql dump %s: %w", filepath.Base(dumpPath), err)
	}
	if !bytes.Contains(tail, []byte("-- Dump completed")) {
		return fmt.Errorf("verify sql dump %s: missing mysqldump completion trailer", filepath.Base(dumpPath))
	}
	return nil
}

func stageSourceDir(src StageSource, stageRoot string, excludes []string) error {
	if strings.TrimSpace(src.SourceDir) == "" || strings.TrimSpace(src.Name) == "" {
		return nil
	}
	info, err := os.Stat(src.SourceDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("source %q is not a directory", src.SourceDir)
	}

	destBase := filepath.Join(stageRoot, src.Name)
	if len(src.AllowedSubdirs) == 0 {
		return copyDirWithExcludes(src.SourceDir, destBase, excludes)
	}
	for _, sub := range src.AllowedSubdirs {
		subClean := filepath.Clean(sub)
		if subClean == "." || subClean == ".." || strings.HasPrefix(subClean, "..") {
			continue
		}
		srcSub := filepath.Join(src.SourceDir, subClean)
		if _, err := os.Stat(srcSub); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := copyDirWithExcludes(srcSub, filepath.Join(destBase, subClean), excludes); err != nil {
			return err
		}
	}
	return nil
}

func copyDirWithExcludes(srcDir, dstDir string, excludes []string) error {
	return filepath.WalkDir(srcDir, func(current string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, current)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dstDir, 0700)
		}
		relSlash := filepath.ToSlash(rel)
		if ShouldExcludePath(relSlash, excludes) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		// Skip symlinks and special files (sockets, pipes, devices) for safety.
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		return copyFile(current, target)
	})
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

type resticStatusMsg struct {
	MessageType      string  `json:"message_type"`
	PercentDone      float64 `json:"percent_done"`
	TotalFiles       int64   `json:"total_files"`
	FilesDone        int64   `json:"files_done"`
	TotalBytes       int64   `json:"total_bytes"`
	BytesDone        int64   `json:"bytes_done"`
	SecondsRemaining int64   `json:"seconds_remaining"`
}

func parseResticStatusLine(line []byte) (resticStatusMsg, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return resticStatusMsg{}, false
	}
	var msg resticStatusMsg
	if err := json.Unmarshal(trimmed, &msg); err != nil {
		return resticStatusMsg{}, false
	}
	if msg.MessageType != "status" {
		return resticStatusMsg{}, false
	}
	return msg, true
}

type resticSummaryMsg struct {
	MessageType         string `json:"message_type"`
	SnapshotID          string `json:"snapshot_id"`
	TotalBytesProcessed int64  `json:"total_bytes_processed"`
	DataAdded           int64  `json:"data_added"`
}

func parseResticBackupSummary(stdout []byte) (snapshotID string, sizeBytes int64) {
	lines := bytes.Split(stdout, []byte{'\n'})
	for _, line := range lines {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			continue
		}
		var msg resticSummaryMsg
		if err := json.Unmarshal(trimmed, &msg); err != nil {
			continue
		}
		if msg.MessageType == "summary" {
			snapshotID = msg.SnapshotID
			if msg.TotalBytesProcessed > 0 {
				sizeBytes = msg.TotalBytesProcessed
			} else {
				sizeBytes = msg.DataAdded
			}
		}
	}
	return snapshotID, sizeBytes
}

// VerifyIntegrity runs `restic check --read-data-subset=5%` and updates `_cluster_state.json`.
func (r *Runner) VerifyIntegrity(ctx context.Context, bwLimit string) (VerifyResult, error) {
	cfg, err := r.requireConfigured()
	if err != nil {
		return VerifyResult{OK: false, VerifiedAt: r.now().UTC().Format(time.RFC3339), Output: err.Error()}, err
	}
	env, err := r.resticEnv(cfg.RootPath)
	if err != nil {
		return VerifyResult{OK: false, VerifiedAt: r.now().UTC().Format(time.RFC3339), Output: err.Error()}, err
	}
	args := []string{"check", "--retry-lock", "2m", "--read-data-subset=5%"}
	args = append(args, resticBwLimitArgs(bwLimit)...)

	stdout, stderr, runErr := r.exec.Run(ctx, env, "restic", args...)
	verifiedAt := r.now().UTC().Format(time.RFC3339)
	output := strings.TrimSpace(strings.TrimSpace(string(stdout)) + "\n" + strings.TrimSpace(string(stderr)))

	okVal := runErr == nil
	state, _ := r.ReadClusterState(ctx)
	if state == nil {
		state = &ClusterState{}
	}
	state.LastVerifyAt = verifiedAt
	state.LastVerifyOk = &okVal
	if runErr != nil {
		state.LastVerifyError = formatCmdErr(runErr, stderr)
	} else {
		state.LastVerifyError = ""
	}
	_ = r.WriteClusterState(ctx, state)

	res := VerifyResult{
		OK:         okVal,
		VerifiedAt: verifiedAt,
		Output:     output,
	}
	if runErr != nil {
		return res, fmt.Errorf("restic check failed: %s", formatCmdErr(runErr, stderr))
	}
	return res, nil
}

// PruneNow runs `restic forget --group-by host ... --prune` using the configured retention policy.
func (r *Runner) PruneNow(ctx context.Context, bwLimit string) (PruneResult, error) {
	cfg, err := r.requireConfigured()
	if err != nil {
		return PruneResult{OK: false, Output: err.Error()}, err
	}
	env, err := r.resticEnv(cfg.RootPath)
	if err != nil {
		return PruneResult{OK: false, Output: err.Error()}, err
	}
	args := []string{
		"forget",
		"--retry-lock", "2m",
		"--group-by", "host",
		"--keep-daily", strconv.Itoa(cfg.Retention.KeepDaily),
		"--keep-weekly", strconv.Itoa(cfg.Retention.KeepWeekly),
		"--keep-monthly", strconv.Itoa(cfg.Retention.KeepMonthly),
		"--prune",
	}
	args = append(args, resticBwLimitArgs(bwLimit)...)
	stdout, stderr, runErr := r.exec.Run(ctx, env, "restic", args...)
	output := strings.TrimSpace(strings.TrimSpace(string(stdout)) + "\n" + strings.TrimSpace(string(stderr)))
	if runErr != nil {
		return PruneResult{OK: false, Output: output}, fmt.Errorf("restic prune failed: %s", formatCmdErr(runErr, stderr))
	}
	return PruneResult{OK: true, Output: output}, nil
}

type rawResticSnapshot struct {
	ID       string   `json:"id"`
	ShortID  string   `json:"short_id"`
	Time     string   `json:"time"`
	Hostname string   `json:"hostname"`
	Tags     []string `json:"tags"`
	Paths    []string `json:"paths"`
}

// ListSnapshots queries `restic snapshots --json`, filters, and sorts newest-first.
func (r *Runner) ListSnapshots(ctx context.Context, filter SnapshotFilter) ([]SnapshotInfo, error) {
	cfg, err := r.requireConfigured()
	if err != nil {
		return []SnapshotInfo{}, err
	}
	env, err := r.resticEnv(cfg.RootPath)
	if err != nil {
		return []SnapshotInfo{}, err
	}

	stdout, stderr, err := r.exec.Run(ctx, env, "restic", "snapshots", "--no-lock", "--json")
	if err != nil {
		if isRepoNotInitialized(err, stderr) {
			return []SnapshotInfo{}, fmt.Errorf("%w: %s", ErrRepoNotInitialized, formatCmdErr(err, stderr))
		}
		return []SnapshotInfo{}, fmt.Errorf("restic snapshots failed: %s", formatCmdErr(err, stderr))
	}
	trimmed := bytes.TrimSpace(stdout)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return []SnapshotInfo{}, nil
	}

	var raw []rawResticSnapshot
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return []SnapshotInfo{}, fmt.Errorf("parse restic snapshots: %w", err)
	}

	filterRunner := strings.ToLower(strings.TrimSpace(filter.Runner))
	if filterRunner == "all" {
		filterRunner = ""
	}
	filterTag := strings.TrimSpace(filter.Tag)

	out := make([]SnapshotInfo, 0, len(raw))
	for _, s := range raw {
		shortID := s.ShortID
		if shortID == "" && len(s.ID) >= 8 {
			shortID = s.ID[:8]
		}
		tags := s.Tags
		if tags == nil {
			tags = []string{}
		}
		paths := s.Paths
		if paths == nil {
			paths = []string{}
		}

		var runner string
		var failover bool
		var hasFilterTag bool
		for _, t := range tags {
			if strings.HasPrefix(t, "runner:") {
				runner = strings.TrimPrefix(t, "runner:")
			}
			if t == "failover" {
				failover = true
			}
			if filterTag != "" && t == filterTag {
				hasFilterTag = true
			}
		}

		if filterRunner != "" && strings.ToLower(runner) != filterRunner {
			continue
		}
		if filterTag != "" && !hasFilterTag {
			continue
		}

		out = append(out, SnapshotInfo{
			ID:       s.ID,
			ShortID:  shortID,
			Time:     s.Time,
			Hostname: s.Hostname,
			Tags:     tags,
			Paths:    paths,
			Runner:   runner,
			Failover: failover,
		})
	}

	sort.SliceStable(out, func(i, j int) bool {
		ti, ei := time.Parse(time.RFC3339Nano, out[i].Time)
		tj, ej := time.Parse(time.RFC3339Nano, out[j].Time)
		if ei == nil && ej == nil {
			return ti.After(tj)
		}
		return out[i].Time > out[j].Time
	})

	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

// AlertCallback is invoked on backup failures, verify failures, and 36h SLA breaches.
type AlertCallback func(id, severity, title, detail string)

// ManagerConfig configures a Manager instance.
type ManagerConfig struct {
	DataDir       string
	RunnerName    string
	Executor      CmdExecutor
	DBDumper      DBDumper
	Sources       []StageSource
	StageBaseDir  string
	MinFreeBytes  uint64
	BwLimit       string
	OnAlert       AlertCallback
	Now           func() time.Time
	LookPath      func(file string) (string, error)
	DiskFreeCheck DiskFreeFunc
}

// Manager coordinates Store, Runner, live pipeline state, background daily/weekly scheduler,
// and 36-hour SLA dead-man's switch alerting.
type Manager struct {
	store  *Store
	runner *Runner
	cfg    ManagerConfig

	mu                 sync.RWMutex
	pipeline           PipelineState
	cachedClusterState *ClusterState
	started            bool
	baseCtx            context.Context
	lastScheduledDate  string
	lastVerifiedDate   string
	lastSLAAlertAt     time.Time
}

// NewManager creates and initializes a backup Manager.
func NewManager(cfg ManagerConfig) (*Manager, error) {
	store, err := NewStore(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	if cfg.RunnerName == "" {
		cfg.RunnerName = RunnerBiznet
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.LookPath == nil {
		cfg.LookPath = exec.LookPath
	}
	store.now = cfg.Now

	runner := NewRunner(store, cfg.Executor)
	runner.now = cfg.Now

	return &Manager{
		store:  store,
		runner: runner,
		cfg:    cfg,
		pipeline: PipelineState{
			Running: false,
			State:   StateIdle,
		},
		baseCtx: context.Background(),
	}, nil
}

// Store returns the underlying persistent Store.
func (m *Manager) Store() *Store {
	return m.store
}

// Runner returns the underlying Runner.
func (m *Manager) Runner() *Runner {
	return m.runner
}

// Start launches the background daily backup, weekly integrity check, and SLA monitor loop.
func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	m.started = true
	if ctx != nil {
		m.baseCtx = ctx
	}
	m.mu.Unlock()

	go m.schedulerLoop(m.baseCtx)
}

func (m *Manager) schedulerLoop(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.tickSchedule(ctx)
		}
	}
}

func (m *Manager) tickSchedule(ctx context.Context) {
	cfg := m.store.Config()
	now := m.cfg.Now()

	// Check 36h SLA dead-man's switch if enabled.
	if cfg.Enabled {
		if m.store.HasRcloneConfig() {
			rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			_, _ = m.ReadClusterState(rctx)
			cancel()
		}
		overdue, hours := m.CheckSLA(now)
		m.mu.Lock()
		if overdue {
			if m.lastSLAAlertAt.IsZero() || now.Sub(m.lastSLAAlertAt) >= 6*time.Hour {
				m.lastSLAAlertAt = now
				cb := m.cfg.OnAlert
				m.mu.Unlock()
				if cb != nil {
					detail := "No successful offsite backup has been recorded yet."
					if hours != nil {
						detail = fmt.Sprintf("Last successful offsite backup was %.1f hours ago (SLA threshold: 36h).", *hours)
					}
					cb("backup-sla-overdue", "critical", "Offsite backup SLA overdue (>36h)", detail)
				}
			} else {
				m.mu.Unlock()
			}
		} else {
			m.lastSLAAlertAt = time.Time{}
			m.mu.Unlock()
		}
	}

	if !cfg.Enabled || !m.store.HasRcloneConfig() {
		return
	}

	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		loc = time.UTC
	}
	localNow := now.In(loc)
	today := localNow.Format("2006-01-02")
	hhmm := localNow.Format("15:04")

	if hhmm != cfg.ScheduleTime {
		return
	}

	m.mu.Lock()
	alreadyRanToday := m.lastScheduledDate == today
	running := m.pipeline.Running
	if !alreadyRanToday && !running {
		m.lastScheduledDate = today
	}
	needWeeklyVerify := false
	if wd, ok := parseWeekday(cfg.WeeklyVerifyDay); ok && localNow.Weekday() == wd && m.lastVerifiedDate != today {
		needWeeklyVerify = true
		m.lastVerifiedDate = today
	}
	m.mu.Unlock()

	if alreadyRanToday || running {
		return
	}

	go func() {
		runCtx, cancel := context.WithTimeout(ctx, DefaultLockTTL)
		defer cancel()
		_, runErr := m.RunBackupNow(runCtx)
		if runErr == nil && needWeeklyVerify {
			vctx, vcancel := context.WithTimeout(ctx, 30*time.Minute)
			defer vcancel()
			_, _ = m.VerifyIntegrity(vctx)
		}
	}()
}

// PipelineState returns a snapshot of the current pipeline state machine.
func (m *Manager) PipelineState() PipelineState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.pipeline
}

// ToolsAvailable checks whether restic, rclone, and pg_restore exist on PATH.
func (m *Manager) ToolsAvailable() ToolsAvailability {
	has := func(bin string) bool {
		_, err := m.cfg.LookPath(bin)
		return err == nil
	}
	return ToolsAvailability{
		Restic:    has("restic"),
		Rclone:    has("rclone"),
		PGRestore: has("pg_restore"),
	}
}

// ReadClusterState fetches <rootPath>/_cluster_state.json and refreshes the local cache.
func (m *Manager) ReadClusterState(ctx context.Context) (*ClusterState, error) {
	st, err := m.runner.ReadClusterState(ctx)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	if st != nil {
		cp := *st
		m.cachedClusterState = &cp
	} else {
		m.cachedClusterState = nil
	}
	m.mu.Unlock()
	return st, nil
}

// CheckSLA evaluates whether the 36-hour SLA threshold has been breached using cached ClusterState.
func (m *Manager) CheckSLA(now time.Time) (overdue bool, hoursSince *float64) {
	cfg := m.store.Config()
	m.mu.RLock()
	var st *ClusterState
	if m.cachedClusterState != nil {
		cp := *m.cachedClusterState
		st = &cp
	}
	m.mu.RUnlock()
	return CheckClusterSLA(now, cfg.Enabled, cfg.EnabledAt, st)
}

// Status returns the sanitized BackupStatusView suitable for GET /api/backup/status and agent tools.
// SECURITY: Never includes RESTIC_PASSWORD or rclone.conf contents.
func (m *Manager) Status(ctx context.Context) BackupStatusView {
	cfg := m.store.Config()
	fp, _ := m.store.KeyFingerprint()
	audit, err := m.store.RecoveryAudit()
	if err != nil || audit == nil {
		audit = []RecoveryAuditEntry{}
	}

	var clusterState *ClusterState
	if m.store.HasRcloneConfig() {
		rctx := ctx
		if rctx == nil {
			rctx = context.Background()
		}
		rctx, cancel := context.WithTimeout(rctx, 5*time.Second)
		st, rerr := m.ReadClusterState(rctx)
		cancel()
		if rerr == nil {
			clusterState = st
		} else {
			m.mu.RLock()
			if m.cachedClusterState != nil {
				cp := *m.cachedClusterState
				clusterState = &cp
			}
			m.mu.RUnlock()
		}
	} else {
		m.mu.RLock()
		if m.cachedClusterState != nil {
			cp := *m.cachedClusterState
			clusterState = &cp
		}
		m.mu.RUnlock()
	}

	overdue, hours := CheckClusterSLA(m.cfg.Now(), cfg.Enabled, cfg.EnabledAt, clusterState)

	return BackupStatusView{
		Config:                cfg,
		KeyFingerprint:        fp,
		RecoveryKeyDownloaded: len(audit) > 0,
		RecoveryAudit:         audit,
		Pipeline:              m.PipelineState(),
		ClusterState:          clusterState,
		SLAOverdue:            overdue,
		HoursSinceLastSuccess: hours,
		ToolsAvailable:        m.ToolsAvailable(),
	}
}

// UpdateConfig validates and saves partial configuration updates and returns the refreshed status view.
func (m *Manager) UpdateConfig(req ConfigUpdateRequest) (BackupStatusView, error) {
	if _, err := m.store.UpdateConfig(req); err != nil {
		return BackupStatusView{}, err
	}
	return m.Status(context.Background()), nil
}

// TestConnection tests rclone connectivity to the configured Google Drive remote.
func (m *Manager) TestConnection(ctx context.Context) (TestResult, error) {
	return m.runner.TestConnection(ctx)
}

// InitRepo initializes the restic repository on Google Drive if needed.
func (m *Manager) InitRepo(ctx context.Context) (InitResult, error) {
	return m.runner.InitRepo(ctx)
}

// TriggerBackup starts an offsite backup asynchronously and immediately returns the active PipelineState.
// Returns ErrBackupAlreadyRunning if a backup is already in progress.
func (m *Manager) TriggerBackup(_ context.Context) (PipelineState, error) {
	if !m.store.HasRcloneConfig() {
		return m.PipelineState(), ErrRcloneNotConfigured
	}

	m.mu.Lock()
	if m.pipeline.Running {
		st := m.pipeline
		m.mu.Unlock()
		return st, ErrBackupAlreadyRunning
	}
	initial := PipelineState{
		Running:   true,
		State:     StateDumpingDB,
		Runner:    m.cfg.RunnerName,
		StartedAt: m.cfg.Now().UTC().Format(time.RFC3339),
		Message:   "Starting offsite backup pipeline",
	}
	m.pipeline = initial
	baseCtx := m.baseCtx
	m.mu.Unlock()

	go func() {
		runCtx, cancel := context.WithTimeout(baseCtx, DefaultLockTTL)
		defer cancel()
		_, _ = m.executeBackupLockedState(runCtx)
	}()

	return initial, nil
}

// RunBackupNow executes a backup synchronously and returns the RunResult.
func (m *Manager) RunBackupNow(ctx context.Context) (RunResult, error) {
	m.mu.Lock()
	if m.pipeline.Running {
		m.mu.Unlock()
		return RunResult{}, ErrBackupAlreadyRunning
	}
	m.pipeline = PipelineState{
		Running:   true,
		State:     StateDumpingDB,
		Runner:    m.cfg.RunnerName,
		StartedAt: m.cfg.Now().UTC().Format(time.RFC3339),
		Message:   "Starting offsite backup pipeline",
	}
	m.mu.Unlock()

	return m.executeBackupLockedState(ctx)
}

func (m *Manager) executeBackupLockedState(ctx context.Context) (RunResult, error) {
	opts := RunOptions{
		Runner:        m.cfg.RunnerName,
		DBDumper:      m.cfg.DBDumper,
		Sources:       m.cfg.Sources,
		StageBaseDir:  m.cfg.StageBaseDir,
		MinFreeBytes:  m.cfg.MinFreeBytes,
		BwLimit:       m.cfg.BwLimit,
		DiskFreeCheck: m.cfg.DiskFreeCheck,
		OnStateChange: func(ps PipelineState) {
			m.mu.Lock()
			m.pipeline = ps
			m.mu.Unlock()
		},
	}

	res, err := m.runner.RunBackup(ctx, opts)
	if err != nil {
		if m.cfg.OnAlert != nil {
			m.cfg.OnAlert("backup-failed", "critical", "Offsite backup failed", err.Error())
		}
		return RunResult{}, err
	}

	// Refresh cached cluster state after successful backup.
	_, _ = m.ReadClusterState(ctx)
	return res, nil
}

// VerifyIntegrity executes `restic check --read-data-subset=5%` and triggers OnAlert on failure.
func (m *Manager) VerifyIntegrity(ctx context.Context) (VerifyResult, error) {
	res, err := m.runner.VerifyIntegrity(ctx, m.cfg.BwLimit)
	if err != nil {
		if m.cfg.OnAlert != nil {
			m.cfg.OnAlert("backup-verify-failed", "critical", "Offsite backup integrity check failed", err.Error())
		}
	}
	_, _ = m.ReadClusterState(ctx)
	return res, err
}

// PruneNow executes `restic forget --prune` using the configured retention policy.
func (m *Manager) PruneNow(ctx context.Context) (PruneResult, error) {
	return m.runner.PruneNow(ctx, m.cfg.BwLimit)
}

// ListSnapshots lists restic snapshots matching filter.
func (m *Manager) ListSnapshots(ctx context.Context, filter SnapshotFilter) ([]SnapshotInfo, error) {
	return m.runner.ListSnapshots(ctx, filter)
}

// DownloadRecoveryKit generates the Recovery Kit plain-text payload and records an audit entry.
func (m *Manager) DownloadRecoveryKit(ip string) (string, error) {
	return m.store.BuildRecoveryKit(ip)
}

// SyncBundle returns the full backup config + secrets for authenticated server -> OPPO A58 sync ONLY.
// SECURITY: NEVER expose to LLM/agent tools or public status APIs!
func (m *Manager) SyncBundle() (SyncBundle, error) {
	return m.store.SyncBundle()
}

func randomRunID() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buf)
}

func formatCmdErr(err error, stderr []byte) string {
	s := strings.TrimSpace(string(stderr))
	if s != "" {
		if len(s) > 400 {
			s = s[:400] + "..."
		}
		return s
	}
	if err != nil {
		return err.Error()
	}
	return "unknown error"
}
