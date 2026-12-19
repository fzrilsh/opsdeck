package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/backup"
)

const (
	defaultFollowerCheckInterval = 15 * time.Minute
	defaultFollowerInitDelay     = 2 * time.Minute
	maxSyncBundleBodyBytes       = 2 << 20
)

// SyncedBackupSummary is the sanitized response returned after pulling config from the hub.
// SECURITY: Never include ResticPassword or RcloneConf in logs or WS responses.
type SyncedBackupSummary struct {
	Config         backup.BackupConfig `json:"config"`
	KeyFingerprint string              `json:"keyFingerprint"`
}

// FollowerBackupManager handles OPPO A58 config/secret sync, anti-double-upload follower
// scheduling, and local atomic backup execution.
type FollowerBackupManager struct {
	cfg           HPConfig
	httpClient    *http.Client
	store         *backup.Store
	runner        *backup.Runner
	exec          backup.CmdExecutor
	now           func() time.Time
	diskFreeFn    backup.DiskFreeFunc
	isWSConnected func() bool

	mu       sync.RWMutex
	running  bool
	pipeline backup.PipelineState
}

func defaultBackupDataDir(cfg HPConfig) string {
	if explicit := strings.TrimSpace(os.Getenv("OPSDECK_HP_BACKUP_DIR")); explicit != "" {
		return explicit
	}
	homeDir, _ := os.UserHomeDir()
	if homeDir == "" {
		homeDir = strings.TrimSpace(os.Getenv("HOME"))
	}
	if homeDir != "" {
		return filepath.Join(homeDir, ".config", "opsdeck", "backup")
	}
	if strings.TrimSpace(cfg.SrvDir) != "" {
		return filepath.Join(cfg.SrvDir, ".config", "opsdeck", "backup")
	}
	return "/data/data/com.termux/files/home/.config/opsdeck/backup"
}

// NewFollowerBackupManager initializes the OPPO A58 backup store (0700 dir, 0600 files) and runner.
func NewFollowerBackupManager(
	cfg HPConfig,
	httpClient *http.Client,
	dataDir string,
	exec backup.CmdExecutor,
	isWSConnected func() bool,
) (*FollowerBackupManager, error) {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = defaultBackupDataDir(cfg)
	}
	store, err := backup.NewStore(dataDir)
	if err != nil {
		return nil, err
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	if exec == nil {
		exec = backup.ExecCmdExecutor{}
	}
	runner := backup.NewRunner(store, exec)

	m := &FollowerBackupManager{
		cfg:           cfg,
		httpClient:    httpClient,
		store:         store,
		runner:        runner,
		exec:          exec,
		now:           time.Now,
		isWSConnected: isWSConnected,
		pipeline: backup.PipelineState{
			Running: false,
			State:   backup.StateIdle,
		},
	}
	m.diskFreeFn = func(_ string) (uint64, error) {
		target := m.cfg.SrvDir
		if strings.TrimSpace(target) == "" {
			target = os.TempDir()
		}
		_, _, avail, ok := statfsBytes(target)
		if !ok {
			return 0, fmt.Errorf("statfs failed for %s", target)
		}
		return avail, nil
	}
	return m, nil
}

// Store returns the underlying persistent backup.Store.
func (m *FollowerBackupManager) Store() *backup.Store {
	return m.store
}

// PipelineState returns a snapshot of the current backup pipeline state.
func (m *FollowerBackupManager) PipelineState() backup.PipelineState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.pipeline
}

// FailoverActive reports whether ~/srv/state/failover.active currently exists.
func (m *FollowerBackupManager) FailoverActive() bool {
	if strings.TrimSpace(m.cfg.SrvDir) == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(m.cfg.SrvDir, "state", "failover.active"))
	return err == nil
}

// SyncConfig pulls GET <HubHTTPURL>/api/agent/backup/config with Bearer auth and persists
// backup-config.json, backup-secret.key, and rclone.conf with strict 0600 permissions.
func (m *FollowerBackupManager) SyncConfig(ctx context.Context) (SyncedBackupSummary, error) {
	hubURL := strings.TrimRight(strings.TrimSpace(m.cfg.HubHTTPURL), "/")
	if hubURL == "" {
		return SyncedBackupSummary{}, errors.New("hub HTTP URL is not configured")
	}
	if strings.TrimSpace(m.cfg.AgentSecret) == "" {
		return SyncedBackupSummary{}, errors.New("agent secret is not configured")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, hubURL+"/api/agent/backup/config", nil)
	if err != nil {
		return SyncedBackupSummary{}, fmt.Errorf("build backup config request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+m.cfg.AgentSecret)
	if m.cfg.DeviceID != "" {
		req.Header.Set("X-OpsDeck-Device-ID", m.cfg.DeviceID)
	}

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return SyncedBackupSummary{}, fmt.Errorf("fetch backup config: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSyncBundleBodyBytes))
	if err != nil {
		return SyncedBackupSummary{}, fmt.Errorf("read backup config response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return SyncedBackupSummary{}, fmt.Errorf("backup config HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var bundle backup.SyncBundle
	if err := json.Unmarshal(body, &bundle); err != nil {
		return SyncedBackupSummary{}, fmt.Errorf("decode backup sync bundle: %w", err)
	}
	if err := m.store.ApplySyncBundle(bundle); err != nil {
		return SyncedBackupSummary{}, fmt.Errorf("persist synced backup bundle: %w", err)
	}

	fp, _ := m.store.KeyFingerprint()
	return SyncedBackupSummary{
		Config:         m.store.Config(),
		KeyFingerprint: fp,
	}, nil
}

// StageSources returns the OPPO A58 local ~/srv staging sources matching the Biznet sync layout.
func (m *FollowerBackupManager) StageSources() []backup.StageSource {
	return []backup.StageSource{
		{
			Name:      "infra",
			SourceDir: filepath.Join(m.cfg.SrvDir, "backups", "infra"),
		},
		{
			Name:           "whanjir_state",
			SourceDir:      filepath.Join(m.cfg.SrvDir, "apps", "whanjir-backend", "data"),
			AllowedSubdirs: []string{"datasets", "outputs"},
		},
		{
			Name:           "pr_social",
			SourceDir:      filepath.Join(m.cfg.SrvDir, "backups", "pr-social-automation"),
			AllowedSubdirs: []string{"data", "profiles"},
		},
	}
}

func (m *FollowerBackupManager) pgBaseArgs() []string {
	host := strings.TrimSpace(m.cfg.PGHost)
	if host == "" {
		host = "127.0.0.1"
	}
	port := m.cfg.PGPort
	if port <= 0 {
		port = 5432
	}
	args := []string{"-h", host, "-p", strconv.Itoa(port)}
	if strings.TrimSpace(m.cfg.PGUser) != "" {
		args = append(args, "-U", strings.TrimSpace(m.cfg.PGUser))
	}
	return args
}

func (m *FollowerBackupManager) dumpLocalPostgres(ctx context.Context, destDir string) ([]string, error) {
	listArgs := append(m.pgBaseArgs(), "-d", "postgres", "-Atqc",
		"SELECT datname FROM pg_database WHERE datistemplate = false AND datallowconn = true ORDER BY datname;")
	stdout, stderr, err := m.exec.Run(ctx, nil, "psql", listArgs...)
	if err != nil {
		return nil, fmt.Errorf("discover local postgres databases: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}

	lines := strings.Split(string(stdout), "\n")
	var dumped []string
	for _, line := range lines {
		db := strings.TrimSpace(line)
		if db == "" || !validPGDBRe.MatchString(db) {
			continue
		}
		outPath := filepath.Join(destDir, db+".dump")
		dumpArgs := append(m.pgBaseArgs(), "-Fc", "--no-owner", "--no-acl", "-f", outPath, db)
		if _, dStderr, derr := m.exec.Run(ctx, nil, "pg_dump", dumpArgs...); derr != nil {
			return nil, fmt.Errorf("pg_dump %s: %w (%s)", db, derr, strings.TrimSpace(string(dStderr)))
		}
		dumped = append(dumped, outPath)
	}
	return dumped, nil
}

func effectiveHPBwLimit(cfg backup.BackupConfig) string {
	bw := strings.TrimSpace(cfg.HPBwLimit)
	if bw == "" {
		return backup.DefaultHPBwLimit
	}
	return bw
}

// TriggerBackup starts the follower backup pipeline asynchronously and immediately returns
// the initial active PipelineState.
func (m *FollowerBackupManager) TriggerBackup(ctx context.Context) (backup.PipelineState, error) {
	if !m.store.HasRcloneConfig() {
		return m.PipelineState(), backup.ErrRcloneNotConfigured
	}

	m.mu.Lock()
	if m.running {
		st := m.pipeline
		m.mu.Unlock()
		return st, backup.ErrBackupAlreadyRunning
	}
	m.running = true
	initial := backup.PipelineState{
		Running:   true,
		State:     backup.StateDumpingDB,
		Runner:    backup.RunnerOppoA58,
		StartedAt: m.now().UTC().Format(time.RFC3339),
		Message:   "Starting OPPO A58 offsite backup pipeline",
	}
	m.pipeline = initial
	m.mu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		runCtx, cancel := context.WithTimeout(ctx, backup.DefaultLockTTL)
		defer cancel()
		if _, err := m.executeBackupLocked(runCtx); err != nil {
			log.Printf("[opsdeck-hp-agent] manual backup failed: %v", err)
		}
	}()

	return initial, nil
}

// RunBackupNow executes the OPPO A58 atomic batch backup pipeline synchronously.
func (m *FollowerBackupManager) RunBackupNow(ctx context.Context) (backup.RunResult, error) {
	if !m.store.HasRcloneConfig() {
		return backup.RunResult{}, backup.ErrRcloneNotConfigured
	}

	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return backup.RunResult{}, backup.ErrBackupAlreadyRunning
	}
	m.running = true
	m.pipeline = backup.PipelineState{
		Running:   true,
		State:     backup.StateDumpingDB,
		Runner:    backup.RunnerOppoA58,
		StartedAt: m.now().UTC().Format(time.RFC3339),
		Message:   "Starting OPPO A58 offsite backup pipeline",
	}
	m.mu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	return m.executeBackupLocked(ctx)
}

func (m *FollowerBackupManager) executeBackupLocked(ctx context.Context) (backup.RunResult, error) {
	defer func() {
		m.mu.Lock()
		m.running = false
		m.mu.Unlock()
	}()

	cfg := m.store.Config()
	stageBase := ""
	if strings.TrimSpace(m.cfg.SrvDir) != "" {
		stageBase = filepath.Join(m.cfg.SrvDir, ".backup-staging")
		defer func() {
			// Remove empty staging parent dir after Runner's temp dir cleanup.
			_ = os.Remove(stageBase)
		}()
	}

	opts := backup.RunOptions{
		Runner:        backup.RunnerOppoA58,
		Failover:      m.FailoverActive(),
		DBDumper:      m.dumpLocalPostgres,
		Sources:       m.StageSources(),
		StageBaseDir:  stageBase,
		MinFreeBytes:  backup.DefaultHPMinFreeBytes,
		BwLimit:       effectiveHPBwLimit(cfg),
		DiskFreeCheck: m.diskFreeFn,
		OnStateChange: func(ps backup.PipelineState) {
			m.mu.Lock()
			m.pipeline = ps
			m.mu.Unlock()
		},
	}

	return m.runner.RunBackup(ctx, opts)
}

// VerifyIntegrity runs `restic check --read-data-subset=5%` using the synced HP bandwidth limit.
func (m *FollowerBackupManager) VerifyIntegrity(ctx context.Context) (backup.VerifyResult, error) {
	if !m.store.HasRcloneConfig() {
		return backup.VerifyResult{
			OK:         false,
			VerifiedAt: m.now().UTC().Format(time.RFC3339),
			Output:     backup.ErrRcloneNotConfigured.Error(),
		}, backup.ErrRcloneNotConfigured
	}
	m.mu.RLock()
	running := m.running
	m.mu.RUnlock()
	if running {
		return backup.VerifyResult{
			OK:         false,
			VerifiedAt: m.now().UTC().Format(time.RFC3339),
			Output:     backup.ErrBackupAlreadyRunning.Error(),
		}, backup.ErrBackupAlreadyRunning
	}
	return m.runner.VerifyIntegrity(ctx, effectiveHPBwLimit(m.store.Config()))
}

// CheckAndRunFollower evaluates anti-double-upload follower eligibility and triggers an
// automatic backup ONLY when:
//   - (!wsConnected || failoverActive)
//   - no successful cluster snapshot within the last 24h
//   - _backup.lock is absent or expired
func (m *FollowerBackupManager) CheckAndRunFollower(ctx context.Context) (ran bool, reason string, err error) {
	cfg := m.store.Config()
	if !cfg.Enabled {
		return false, "offsite backup is disabled in config", nil
	}
	if !m.store.HasRcloneConfig() {
		return false, "rclone.conf is not configured on follower", nil
	}

	wsConnected := false
	if m.isWSConnected != nil {
		wsConnected = m.isWSConnected()
	}
	failoverActive := m.FailoverActive()

	// Fast pre-check: avoid polling Google Drive when Biznet leader is connected and failover is inactive.
	if ok, rsn := backup.ShouldFollowerRun(m.now(), wsConnected, failoverActive, nil, nil); !ok {
		return false, rsn, nil
	}

	if ctx == nil {
		ctx = context.Background()
	}
	stateCtx, stateCancel := context.WithTimeout(ctx, 20*time.Second)
	clusterState, err := m.runner.ReadClusterState(stateCtx)
	stateCancel()
	if err != nil {
		return false, "unable to verify _cluster_state.json", err
	}

	lockCtx, lockCancel := context.WithTimeout(ctx, 20*time.Second)
	lock, err := m.runner.ReadLock(lockCtx)
	lockCancel()
	if err != nil {
		return false, "unable to verify _backup.lock", err
	}

	shouldRun, rsn := backup.ShouldFollowerRun(m.now(), wsConnected, failoverActive, clusterState, lock)
	if !shouldRun {
		return false, rsn, nil
	}

	runCtx, runCancel := context.WithTimeout(ctx, backup.DefaultLockTTL)
	defer runCancel()
	if _, err := m.RunBackupNow(runCtx); err != nil {
		return true, rsn, err
	}
	return true, rsn, nil
}

// StartFollowerLoop runs the periodic anti-double-upload follower check independent of WS connection state.
func (m *FollowerBackupManager) StartFollowerLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = defaultFollowerCheckInterval
	}
	initDelay := defaultFollowerInitDelay
	if interval < initDelay {
		initDelay = interval
	}

	initTimer := time.NewTimer(initDelay)
	ticker := time.NewTicker(interval)
	defer initTimer.Stop()
	defer ticker.Stop()

	runCheck := func() {
		ran, reason, err := m.CheckAndRunFollower(ctx)
		if err != nil {
			log.Printf("[opsdeck-hp-agent] follower backup check error (%s): %v", reason, err)
		} else if ran {
			log.Printf("[opsdeck-hp-agent] follower backup completed (%s)", reason)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-initTimer.C:
			runCheck()
		case <-ticker.C:
			runCheck()
		}
	}
}
