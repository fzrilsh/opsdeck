package backup

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/db"
)

const (
	configFileName         = "backup-config.json"
	secretKeyFileName      = "backup-secret.key"
	rcloneConfFileName     = "rclone.conf"
	recoveryAuditFileName  = "backup-recovery-audit.json"
	backupConfigSettingKey = "backup_config"
	maxAuditEntries        = 200
)

// Store manages thread-safe persistent backup configuration, encryption key,
// rclone credentials, and recovery-kit download audit logs on disk (0600 files)
// and optionally in PostgreSQL (app_settings + backup_audit).
type Store struct {
	mu      sync.RWMutex
	dataDir string
	pg      *db.DB
	cfg     BackupConfig
	now     func() time.Time
}

// NewStore initializes the backup store in dataDir, creating the directory (0700)
// and auto-generating a 32-byte random base64url backup-secret.key (0600) if missing.
func NewStore(dataDir string) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("%w: dataDir is required", ErrInvalidConfig)
	}
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, fmt.Errorf("create backup data dir: %w", err)
	}
	// Best-effort tighten directory permissions.
	_ = os.Chmod(dataDir, 0700)

	s := &Store{
		dataDir: dataDir,
		cfg:     DefaultConfig(),
		now:     time.Now,
	}

	if err := s.ensureSecretKeyLocked(); err != nil {
		return nil, err
	}
	if err := s.loadOrInitConfigLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

// SetDB attaches a PostgreSQL *db.DB backend for backup_config and backup_audit persistence.
// Raw secret files (backup-secret.key and rclone.conf) intentionally remain on disk (0600).
func (s *Store) SetDB(pgDB *db.DB) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pg = pgDB
	if pgDB == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cfg := DefaultConfig()
	found, err := pgDB.GetSetting(ctx, backupConfigSettingKey, &cfg)
	if err != nil {
		return err
	}
	if found {
		normalizeLoadedBackupConfig(&cfg, s.now().UTC())
		cfg.HasRcloneConfig = s.hasRcloneConfigLocked()
		s.cfg = cfg
		return nil
	}

	persisted := s.cfg
	persisted.HasRcloneConfig = s.hasRcloneConfigLocked()
	return pgDB.SetSetting(ctx, backupConfigSettingKey, persisted)
}

func normalizeLoadedBackupConfig(cfg *BackupConfig, now time.Time) {
	if cfg.Excludes == nil {
		cfg.Excludes = []string{}
	}
	if cfg.Timezone == "" {
		cfg.Timezone = DefaultTimezone
	}
	if cfg.WeeklyVerifyDay == "" {
		cfg.WeeklyVerifyDay = DefaultWeeklyVerifyDay
	}
	if cfg.ScheduleTime == "" {
		cfg.ScheduleTime = DefaultScheduleTime
	}
	if cfg.RootPath == "" {
		cfg.RootPath = DefaultRootPath
	}
	if cfg.Enabled && strings.TrimSpace(cfg.EnabledAt) == "" {
		cfg.EnabledAt = now.UTC().Format(time.RFC3339)
	}
}

// DataDir returns the root directory holding backup state files.
func (s *Store) DataDir() string {
	return s.dataDir
}

// RcloneConfigPath returns the absolute path to rclone.conf.
func (s *Store) RcloneConfigPath() string {
	return filepath.Join(s.dataDir, rcloneConfFileName)
}

func (s *Store) configPath() string {
	return filepath.Join(s.dataDir, configFileName)
}

func (s *Store) secretKeyPath() string {
	return filepath.Join(s.dataDir, secretKeyFileName)
}

func (s *Store) auditPath() string {
	return filepath.Join(s.dataDir, recoveryAuditFileName)
}

func (s *Store) ensureSecretKeyLocked() error {
	keyPath := s.secretKeyPath()
	raw, err := os.ReadFile(keyPath)
	if err == nil && strings.TrimSpace(string(raw)) != "" {
		_ = os.Chmod(keyPath, 0600)
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read backup secret key: %w", err)
	}

	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Errorf("generate backup secret key: %w", err)
	}
	password := base64.RawURLEncoding.EncodeToString(buf)
	if err := writeFileAtomic0600(keyPath, []byte(password+"\n")); err != nil {
		return fmt.Errorf("write backup secret key: %w", err)
	}
	return nil
}

func (s *Store) loadOrInitConfigLocked() error {
	cfgPath := s.configPath()
	raw, err := os.ReadFile(cfgPath)
	if errors.Is(err, os.ErrNotExist) {
		cfg := DefaultConfig()
		cfg.HasRcloneConfig = s.hasRcloneConfigLocked()
		s.cfg = cfg
		return s.saveConfigLocked(cfg)
	}
	if err != nil {
		return fmt.Errorf("read backup config: %w", err)
	}

	cfg := DefaultConfig()
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("parse backup config: %w", err)
	}
	needsPersist := cfg.Enabled && strings.TrimSpace(cfg.EnabledAt) == ""
	normalizeLoadedBackupConfig(&cfg, s.now().UTC())
	cfg.HasRcloneConfig = s.hasRcloneConfigLocked()
	s.cfg = cfg
	if needsPersist {
		return s.saveConfigLocked(cfg)
	}
	return nil
}

func (s *Store) saveConfigLocked(cfg BackupConfig) error {
	// Never persist HasRcloneConfig as authoritative secret state; it is always derived
	// from rclone.conf on disk, and secrets are NEVER stored in backup-config.json.
	persisted := cfg
	persisted.HasRcloneConfig = s.hasRcloneConfigLocked()
	if persisted.Excludes == nil {
		persisted.Excludes = []string{}
	}

	if s.pg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := s.pg.SetSetting(ctx, backupConfigSettingKey, persisted)
		cancel()
		if err != nil {
			return fmt.Errorf("write backup config to postgres: %w", err)
		}
	}

	data, err := json.MarshalIndent(persisted, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal backup config: %w", err)
	}
	data = append(data, '\n')
	if err := writeFileAtomic0600(s.configPath(), data); err != nil {
		return fmt.Errorf("write backup config: %w", err)
	}
	return nil
}

func (s *Store) hasRcloneConfigLocked() bool {
	raw, err := os.ReadFile(s.RcloneConfigPath())
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(raw)) != ""
}

// HasRcloneConfig reports whether a non-empty rclone.conf exists on disk.
func (s *Store) HasRcloneConfig() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.hasRcloneConfigLocked()
}

// Config returns a copy of the current non-secret BackupConfig.
func (s *Store) Config() BackupConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cfg := s.cfg
	cfg.HasRcloneConfig = s.hasRcloneConfigLocked()
	if cfg.Excludes != nil {
		ex := make([]string, len(cfg.Excludes))
		copy(ex, cfg.Excludes)
		cfg.Excludes = ex
	} else {
		cfg.Excludes = []string{}
	}
	return cfg
}

// UpdateConfig validates and persists partial updates to backup-config.json (and Postgres if attached)
// and optionally writes a new write-only rclone.conf (0600).
func (s *Store) UpdateConfig(req ConfigUpdateRequest) (BackupConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := s.cfg
	if next.Excludes != nil {
		ex := make([]string, len(next.Excludes))
		copy(ex, next.Excludes)
		next.Excludes = ex
	}

	if req.Enabled != nil {
		if *req.Enabled && (!s.cfg.Enabled || strings.TrimSpace(next.EnabledAt) == "") {
			next.EnabledAt = s.now().UTC().Format(time.RFC3339)
		} else if !*req.Enabled {
			next.EnabledAt = ""
		}
		next.Enabled = *req.Enabled
	}
	if req.RootPath != nil {
		// Validate raw input before any trimming so leading/trailing spaces are rejected.
		if err := ValidateRootPath(*req.RootPath); err != nil {
			return BackupConfig{}, err
		}
		next.RootPath = strings.TrimRight(*req.RootPath, "/")
	}
	if req.ScheduleTime != nil {
		next.ScheduleTime = strings.TrimSpace(*req.ScheduleTime)
	}
	if req.Timezone != nil {
		next.Timezone = strings.TrimSpace(*req.Timezone)
	}
	if req.Retention != nil {
		next.Retention = *req.Retention
	}
	if req.Excludes != nil {
		cleaned := make([]string, 0, len(*req.Excludes))
		for _, item := range *req.Excludes {
			trimmed := strings.TrimSpace(item)
			if trimmed == "" {
				continue
			}
			cleaned = append(cleaned, trimmed)
		}
		next.Excludes = cleaned
	}
	if req.HPBwLimit != nil {
		next.HPBwLimit = *req.HPBwLimit
	}
	if req.WeeklyVerifyDay != nil {
		next.WeeklyVerifyDay = strings.TrimSpace(*req.WeeklyVerifyDay)
	}

	if err := ValidateConfig(next); err != nil {
		return BackupConfig{}, err
	}

	if req.RcloneConf != nil && strings.TrimSpace(*req.RcloneConf) != "" {
		content := strings.TrimRight(*req.RcloneConf, "\r\n") + "\n"
		if err := writeFileAtomic0600(s.RcloneConfigPath(), []byte(content)); err != nil {
			return BackupConfig{}, fmt.Errorf("write rclone.conf: %w", err)
		}
	}

	next.HasRcloneConfig = s.hasRcloneConfigLocked()
	if err := s.saveConfigLocked(next); err != nil {
		return BackupConfig{}, err
	}
	s.cfg = next

	out := next
	if out.Excludes != nil {
		ex := make([]string, len(out.Excludes))
		copy(ex, out.Excludes)
		out.Excludes = ex
	} else {
		out.Excludes = []string{}
	}
	return out, nil
}

// ResticPassword reads the encryption password from backup-secret.key.
// SECURITY: Never log or expose this value in public APIs or LLM/agent tool responses.
func (s *Store) ResticPassword() (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.resticPasswordLocked()
}

func (s *Store) resticPasswordLocked() (string, error) {
	raw, err := os.ReadFile(s.secretKeyPath())
	if err != nil {
		return "", fmt.Errorf("read backup secret key: %w", err)
	}
	pw := strings.TrimSpace(string(raw))
	if pw == "" {
		return "", errors.New("backup secret key is empty")
	}
	return pw, nil
}

// KeyFingerprint computes the non-secret SHA-256 fingerprint of the restic password.
func (s *Store) KeyFingerprint() (string, error) {
	pw, err := s.ResticPassword()
	if err != nil {
		return "", err
	}
	return KeyFingerprint(pw), nil
}

// RcloneConfigContent reads the raw contents of rclone.conf (returns "" if absent).
// SECURITY: Never log or expose this value in public APIs or LLM/agent tool responses.
func (s *Store) RcloneConfigContent() (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rcloneConfigContentLocked()
}

func (s *Store) rcloneConfigContentLocked() (string, error) {
	raw, err := os.ReadFile(s.RcloneConfigPath())
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read rclone.conf: %w", err)
	}
	return string(raw), nil
}

// RecoveryAudit returns all recorded recovery-kit download audit entries.
func (s *Store) RecoveryAudit() ([]RecoveryAuditEntry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.pg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		rows, err := s.pg.Pool().Query(
			ctx,
			`SELECT timestamp, ip FROM (
				SELECT timestamp, ip, id FROM backup_audit ORDER BY id DESC LIMIT $1
			 ) sub ORDER BY id ASC`,
			maxAuditEntries,
		)
		if err != nil {
			return nil, fmt.Errorf("read recovery audit log from postgres: %w", err)
		}
		defer rows.Close()
		out := make([]RecoveryAuditEntry, 0)
		for rows.Next() {
			var ts time.Time
			var ip string
			if err := rows.Scan(&ts, &ip); err != nil {
				return nil, err
			}
			out = append(out, RecoveryAuditEntry{
				DownloadedAt: ts.UTC().Format(time.RFC3339),
				IP:           ip,
			})
		}
		return out, rows.Err()
	}
	return s.readAuditLocked()
}

func (s *Store) readAuditLocked() ([]RecoveryAuditEntry, error) {
	raw, err := os.ReadFile(s.auditPath())
	if errors.Is(err, os.ErrNotExist) {
		return []RecoveryAuditEntry{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read recovery audit log: %w", err)
	}
	var entries []RecoveryAuditEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("parse recovery audit log: %w", err)
	}
	if entries == nil {
		entries = []RecoveryAuditEntry{}
	}
	return entries, nil
}

func (s *Store) appendAuditLocked(entry RecoveryAuditEntry, fingerprint string, ts time.Time) error {
	if s.pg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err := s.pg.Pool().Exec(
			ctx,
			`INSERT INTO backup_audit (timestamp, ip, fingerprint, action) VALUES ($1, $2, $3, 'recovery_kit_download')`,
			ts.UTC(), entry.IP, fingerprint,
		)
		cancel()
		if err != nil {
			return fmt.Errorf("write recovery audit log to postgres: %w", err)
		}
	}

	entries, err := s.readAuditLocked()
	if err != nil {
		entries = []RecoveryAuditEntry{}
	}
	entries = append(entries, entry)
	if len(entries) > maxAuditEntries {
		entries = entries[len(entries)-maxAuditEntries:]
	}
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal recovery audit log: %w", err)
	}
	data = append(data, '\n')
	if err := writeFileAtomic0600(s.auditPath(), data); err != nil {
		return fmt.Errorf("write recovery audit log: %w", err)
	}
	return nil
}

// BuildRecoveryKit constructs the plain-text Offsite Backup Recovery Kit containing
// RESTIC_PASSWORD, keyFingerprint, rclone remote + rootPath, repoURL, and ready-to-run
// 1-line restore commands for macOS and Linux, and appends a download audit entry.
func (s *Store) BuildRecoveryKit(ip string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	pw, err := s.resticPasswordLocked()
	if err != nil {
		return "", err
	}
	now := s.now().UTC()
	fp := KeyFingerprint(pw)
	rootPath := s.cfg.RootPath
	remote := RemoteName(rootPath)
	repoURL := RepoURL(rootPath)

	cleanIP := strings.TrimSpace(ip)
	if cleanIP == "" {
		cleanIP = "unknown"
	}

	if err := s.appendAuditLocked(RecoveryAuditEntry{
		DownloadedAt: now.Format(time.RFC3339),
		IP:           cleanIP,
	}, fp, now); err != nil {
		return "", err
	}

	var b strings.Builder
	b.WriteString("========================================================================\n")
	b.WriteString("OPSDECK OFFSITE BACKUP RECOVERY KIT\n")
	b.WriteString("KEEP THIS FILE OFFLINE AND SECURE (PASSWORD MANAGER / ENCRYPTED DRIVE)\n")
	b.WriteString("WITHOUT RESTIC_PASSWORD, GOOGLE DRIVE BACKUPS CANNOT BE DECRYPTED!\n")
	b.WriteString("========================================================================\n\n")
	b.WriteString(fmt.Sprintf("Generated At      : %s\n", now.Format(time.RFC3339)))
	b.WriteString(fmt.Sprintf("Key Fingerprint   : %s\n", fp))
	b.WriteString(fmt.Sprintf("Rclone Remote     : %s\n", remote))
	b.WriteString(fmt.Sprintf("Backup Root Path  : %s\n", rootPath))
	b.WriteString(fmt.Sprintf("Restic Repository : %s\n", repoURL))
	b.WriteString(fmt.Sprintf("RESTIC_PASSWORD   : %s\n\n", pw))

	b.WriteString("------------------------------------------------------------------------\n")
	b.WriteString("1-LINE RESTORE COMMAND (macOS)\n")
	b.WriteString("------------------------------------------------------------------------\n")
	b.WriteString("Prerequisite: brew install restic rclone postgresql@16 && rclone config (ensure remote \"" + remote + "\" is configured)\n")
	b.WriteString(fmt.Sprintf(
		"RESTIC_REPOSITORY='%s' RESTIC_PASSWORD='%s' restic restore latest --target ./opsdeck-restore\n\n",
		shellSingleQuoteEscape(repoURL),
		shellSingleQuoteEscape(pw),
	))

	b.WriteString("------------------------------------------------------------------------\n")
	b.WriteString("1-LINE RESTORE COMMAND (Linux)\n")
	b.WriteString("------------------------------------------------------------------------\n")
	b.WriteString("Prerequisite: sudo apt-get install -y restic rclone postgresql-client && rclone config (ensure remote \"" + remote + "\" is configured)\n")
	b.WriteString(fmt.Sprintf(
		"RESTIC_REPOSITORY='%s' RESTIC_PASSWORD='%s' restic restore latest --target /tmp/opsdeck-restore\n\n",
		shellSingleQuoteEscape(repoURL),
		shellSingleQuoteEscape(pw),
	))

	b.WriteString("------------------------------------------------------------------------\n")
	b.WriteString("LIST SNAPSHOTS & RESTORE POSTGRESQL DUMPS\n")
	b.WriteString("------------------------------------------------------------------------\n")
	b.WriteString(fmt.Sprintf(
		"RESTIC_REPOSITORY='%s' RESTIC_PASSWORD='%s' restic snapshots\n",
		shellSingleQuoteEscape(repoURL),
		shellSingleQuoteEscape(pw),
	))
	b.WriteString("pg_restore --list ./opsdeck-restore/*/postgres/<dbname>.dump\n")
	b.WriteString("pg_restore --clean --if-exists --no-owner -d <dbname> ./opsdeck-restore/*/postgres/<dbname>.dump\n")

	return b.String(), nil
}

// SyncBundle returns the full backup configuration, restic password, key fingerprint,
// and rclone.conf for authenticated server -> OPPO A58 follower sync ONLY.
//
// SECURITY: NEVER expose SyncBundle, ResticPassword, or RcloneConf to LLM/agent tools
// or public status APIs!
func (s *Store) SyncBundle() (SyncBundle, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	pw, err := s.resticPasswordLocked()
	if err != nil {
		return SyncBundle{}, err
	}
	rcloneConf, err := s.rcloneConfigContentLocked()
	if err != nil {
		return SyncBundle{}, err
	}

	cfg := s.cfg
	cfg.HasRcloneConfig = strings.TrimSpace(rcloneConf) != ""
	if cfg.Excludes != nil {
		ex := make([]string, len(cfg.Excludes))
		copy(ex, cfg.Excludes)
		cfg.Excludes = ex
	} else {
		cfg.Excludes = []string{}
	}

	return SyncBundle{
		Config:         cfg,
		ResticPassword: pw,
		KeyFingerprint: KeyFingerprint(pw),
		RcloneConf:     rcloneConf,
	}, nil
}

// ApplySyncBundle validates and persists a SyncBundle received by the OPPO A58 follower
// into backup-config.json, backup-secret.key, and rclone.conf with strict 0600 permissions.
func (s *Store) ApplySyncBundle(bundle SyncBundle) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := ValidateConfig(bundle.Config); err != nil {
		return err
	}
	if strings.TrimSpace(bundle.ResticPassword) != "" {
		if err := writeFileAtomic0600(s.secretKeyPath(), []byte(strings.TrimSpace(bundle.ResticPassword)+"\n")); err != nil {
			return fmt.Errorf("write synced backup secret key: %w", err)
		}
	}
	if strings.TrimSpace(bundle.RcloneConf) != "" {
		content := strings.TrimRight(bundle.RcloneConf, "\r\n") + "\n"
		if err := writeFileAtomic0600(s.RcloneConfigPath(), []byte(content)); err != nil {
			return fmt.Errorf("write synced rclone.conf: %w", err)
		}
	}

	cfg := bundle.Config
	cfg.RootPath = strings.TrimRight(cfg.RootPath, "/")
	if cfg.Excludes == nil {
		cfg.Excludes = []string{}
	}
	cfg.HasRcloneConfig = s.hasRcloneConfigLocked()
	if err := s.saveConfigLocked(cfg); err != nil {
		return err
	}
	s.cfg = cfg
	return nil
}

func shellSingleQuoteEscape(s string) string {
	return strings.ReplaceAll(s, "'", `'\''`)
}

func writeFileAtomic0600(target string, data []byte) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	cleanup = false
	_ = os.Chmod(target, 0600)
	return nil
}
