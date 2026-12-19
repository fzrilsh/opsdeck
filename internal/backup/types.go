package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

const (
	DefaultRootPath            = "gdrive:opsdeck-backups"
	DefaultScheduleTime        = "03:00"
	DefaultTimezone            = "Asia/Jakarta"
	DefaultHPBwLimit           = "2M"
	DefaultWeeklyVerifyDay     = "Sunday"
	DefaultKeepDaily           = 7
	DefaultKeepWeekly          = 4
	DefaultKeepMonthly         = 3
	DefaultLockTTL             = 2 * time.Hour
	DefaultSLAHours            = 36.0
	DefaultFollowerStaleWindow = 24 * time.Hour
	DefaultHPMinFreeBytes      = uint64(3) << 30 // 3 GiB
	DefaultResticHost          = "opsdeck-cluster"
)

// Pipeline state constants.
const (
	StateIdle      = "idle"
	StateDumpingDB = "dumping_db"
	StateStaging   = "staging"
	StateVerifying = "verifying"
	StateUploading = "uploading"
	StatePruning   = "pruning"
	StateDone      = "done"
	StateFailed    = "failed"
)

// Runner identifier constants.
const (
	RunnerBiznet  = "biznet"
	RunnerOppoA58 = "oppo-a58"
	RunnerAuto    = "auto"
)

var (
	ErrInvalidConfig        = errors.New("invalid backup configuration")
	ErrRcloneNotConfigured  = errors.New("rclone.conf is not configured")
	ErrRepoNotInitialized   = errors.New("restic repository is not initialized")
	ErrBackupAlreadyRunning = errors.New("backup pipeline is already running")
	ErrLockHeld             = errors.New("backup lock is currently held")
	ErrInsufficientDisk     = errors.New("insufficient free disk space for backup staging")
)

// DefaultExcludes returns a fresh copy of the default centralized exclude patterns.
func DefaultExcludes() []string {
	return []string{
		"Cache/",
		"Code Cache/",
		"GPUCache/",
		"ShaderCache/",
		"Service Worker/CacheStorage/",
		"*.log",
		"node_modules/",
	}
}

// RetentionPolicy configures restic forget --prune retention windows.
type RetentionPolicy struct {
	KeepDaily   int `json:"keepDaily"`
	KeepWeekly  int `json:"keepWeekly"`
	KeepMonthly int `json:"keepMonthly"`
}

// BackupConfig holds the non-secret backup configuration persisted in backup-config.json.
// RESTIC_PASSWORD and rclone.conf are NEVER stored in this struct or JSON file.
type BackupConfig struct {
	Enabled         bool            `json:"enabled"`
	EnabledAt       string          `json:"enabledAt,omitempty"`
	RootPath        string          `json:"rootPath"`
	ScheduleTime    string          `json:"scheduleTime"`
	Timezone        string          `json:"timezone"`
	Retention       RetentionPolicy `json:"retention"`
	Excludes        []string        `json:"excludes"`
	HPBwLimit       string          `json:"hpBwLimit"`
	WeeklyVerifyDay string          `json:"weeklyVerifyDay"`
	HasRcloneConfig bool            `json:"hasRcloneConfig"`
}

// DefaultConfig returns a BackupConfig populated with safe defaults.
func DefaultConfig() BackupConfig {
	return BackupConfig{
		Enabled:      false,
		RootPath:     DefaultRootPath,
		ScheduleTime: DefaultScheduleTime,
		Timezone:     DefaultTimezone,
		Retention: RetentionPolicy{
			KeepDaily:   DefaultKeepDaily,
			KeepWeekly:  DefaultKeepWeekly,
			KeepMonthly: DefaultKeepMonthly,
		},
		Excludes:        DefaultExcludes(),
		HPBwLimit:       DefaultHPBwLimit,
		WeeklyVerifyDay: DefaultWeeklyVerifyDay,
		HasRcloneConfig: false,
	}
}

// ConfigUpdateRequest contains optional fields for updating backup config.
// RcloneConf is strictly write-only and is NEVER echoed back in any response.
type ConfigUpdateRequest struct {
	Enabled         *bool            `json:"enabled,omitempty"`
	RootPath        *string          `json:"rootPath,omitempty"`
	ScheduleTime    *string          `json:"scheduleTime,omitempty"`
	Timezone        *string          `json:"timezone,omitempty"`
	Retention       *RetentionPolicy `json:"retention,omitempty"`
	Excludes        *[]string        `json:"excludes,omitempty"`
	HPBwLimit       *string          `json:"hpBwLimit,omitempty"`
	WeeklyVerifyDay *string          `json:"weeklyVerifyDay,omitempty"`
	RcloneConf      *string          `json:"rcloneConf,omitempty"`
}

// ClusterState mirrors <rootPath>/_cluster_state.json stored on Google Drive.
type ClusterState struct {
	LastSuccessAt   string `json:"lastSuccessAt,omitempty"`
	LastRunner      string `json:"lastRunner,omitempty"` // "biznet" | "oppo-a58"
	SnapshotID      string `json:"snapshotId,omitempty"`
	SizeBytes       int64  `json:"sizeBytes"`
	KeyFingerprint  string `json:"keyFingerprint,omitempty"`
	FailoverTag     bool   `json:"failoverTag"`
	LastVerifyAt    string `json:"lastVerifyAt,omitempty"`
	LastVerifyOk    *bool  `json:"lastVerifyOk,omitempty"`
	LastVerifyError string `json:"lastVerifyError,omitempty"`
}

// BackupLock mirrors <rootPath>/_backup.lock used for leader-follower mutual exclusion.
type BackupLock struct {
	Runner     string `json:"runner"`
	AcquiredAt string `json:"acquiredAt"`
	ExpiresAt  string `json:"expiresAt"`
	RunID      string `json:"runId"`
}

// PipelineState represents the live state machine of a backup run.
type PipelineState struct {
	Running          bool    `json:"running"`
	State            string  `json:"state"` // idle|dumping_db|staging|verifying|uploading|pruning|done|failed
	Runner           string  `json:"runner,omitempty"`
	StartedAt        string  `json:"startedAt,omitempty"`
	FinishedAt       string  `json:"finishedAt,omitempty"`
	Message          string  `json:"message,omitempty"`
	Error            string  `json:"error,omitempty"`
	ProgressPercent  float64 `json:"progressPercent,omitempty"`
	BytesDone        int64   `json:"bytesDone,omitempty"`
	BytesTotal       int64   `json:"bytesTotal,omitempty"`
	FilesDone        int64   `json:"filesDone,omitempty"`
	FilesTotal       int64   `json:"filesTotal,omitempty"`
	SecondsRemaining int64   `json:"secondsRemaining,omitempty"`
}

// SnapshotInfo describes a single restic snapshot.
type SnapshotInfo struct {
	ID       string   `json:"id"`
	ShortID  string   `json:"shortId"`
	Time     string   `json:"time"`
	Hostname string   `json:"hostname"`
	Tags     []string `json:"tags"`
	Paths    []string `json:"paths"`
	Runner   string   `json:"runner,omitempty"`
	Failover bool     `json:"failover"`
}

// SnapshotFilter filters snapshots returned by ListSnapshots.
type SnapshotFilter struct {
	Limit  int
	Runner string
	Tag    string
}

// RecoveryAuditEntry records a PIN-verified download of the Recovery Kit.
type RecoveryAuditEntry struct {
	DownloadedAt string `json:"downloadedAt"`
	IP           string `json:"ip"`
}

// ToolsAvailability reports whether required CLI binaries are installed locally.
type ToolsAvailability struct {
	Restic    bool `json:"restic"`
	Rclone    bool `json:"rclone"`
	PGRestore bool `json:"pgRestore"`
}

// BackupStatusView is the sanitized public status payload returned by GET /api/backup/status.
// It NEVER contains RESTIC_PASSWORD or rclone.conf contents.
type BackupStatusView struct {
	Config                BackupConfig         `json:"config"`
	KeyFingerprint        string               `json:"keyFingerprint"`
	RecoveryKeyDownloaded bool                 `json:"recoveryKeyDownloaded"`
	RecoveryAudit         []RecoveryAuditEntry `json:"recoveryAudit"`
	Pipeline              PipelineState        `json:"pipeline"`
	ClusterState          *ClusterState        `json:"clusterState"`
	SLAOverdue            bool                 `json:"slaOverdue"`
	HoursSinceLastSuccess *float64             `json:"hoursSinceLastSuccess"`
	ToolsAvailable        ToolsAvailability    `json:"toolsAvailable"`
}

// SyncBundle carries backup configuration and secrets for authenticated server -> OPPO A58 sync ONLY.
// SECURITY: NEVER expose SyncBundle, ResticPassword, or RcloneConf to LLM/agent tools or public status APIs!
type SyncBundle struct {
	Config         BackupConfig `json:"config"`
	ResticPassword string       `json:"resticPassword"`
	KeyFingerprint string       `json:"keyFingerprint"`
	RcloneConf     string       `json:"rcloneConf"`
}

// TestResult is returned by TestConnection.
type TestResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// InitResult is returned by InitRepo.
type InitResult struct {
	OK                 bool   `json:"ok"`
	Message            string `json:"message"`
	AlreadyInitialized bool   `json:"alreadyInitialized,omitempty"`
}

// VerifyResult is returned by VerifyIntegrity.
type VerifyResult struct {
	OK         bool   `json:"ok"`
	VerifiedAt string `json:"verifiedAt"`
	Output     string `json:"output"`
}

// PruneResult is returned by PruneNow.
type PruneResult struct {
	OK     bool   `json:"ok"`
	Output string `json:"output"`
}

var (
	remoteNameRe = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_-]{0,63}$`)
	bwLimitRe    = regexp.MustCompile(`^(?i)(off|0|[0-9]+(\.[0-9]+)?(B|K|M|G|T|Ki|Mi|Gi|Ti)?)$`)
)

const forbiddenRootPathChars = ";|&$`\"\\\n\r\x00\t()<>?*{}[]!#~"

// ValidateRootPath enforces strict `<remote>:<path>` validation to prevent
// path traversal, flag injection, and shell metacharacter injection.
func ValidateRootPath(raw string) error {
	if raw == "" {
		return fmt.Errorf("%w: rootPath is required", ErrInvalidConfig)
	}
	if len(raw) > 256 {
		return fmt.Errorf("%w: rootPath exceeds 256 characters", ErrInvalidConfig)
	}
	if strings.TrimSpace(raw) != raw {
		return fmt.Errorf("%w: rootPath must not have leading or trailing whitespace", ErrInvalidConfig)
	}
	if strings.HasPrefix(raw, "-") {
		return fmt.Errorf("%w: rootPath must not start with '-'", ErrInvalidConfig)
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: rootPath contains control characters", ErrInvalidConfig)
		}
	}
	if strings.ContainsAny(raw, forbiddenRootPathChars) {
		return fmt.Errorf("%w: rootPath contains forbidden metacharacters", ErrInvalidConfig)
	}

	colonIdx := strings.IndexByte(raw, ':')
	if colonIdx <= 0 {
		return fmt.Errorf("%w: rootPath must match <remote>:<path>", ErrInvalidConfig)
	}
	remote := raw[:colonIdx]
	pathPart := raw[colonIdx+1:]

	if strings.ContainsRune(pathPart, ':') {
		return fmt.Errorf("%w: rootPath path must not contain ':'", ErrInvalidConfig)
	}
	if !remoteNameRe.MatchString(remote) {
		return fmt.Errorf("%w: invalid remote name %q (must match [a-zA-Z0-9_-]{1,64} without leading '-')", ErrInvalidConfig, remote)
	}

	if pathPart == "" {
		return fmt.Errorf("%w: rootPath must include a non-empty relative path after ':'", ErrInvalidConfig)
	}
	if strings.TrimSpace(pathPart) != pathPart {
		return fmt.Errorf("%w: rootPath path must not have leading or trailing spaces", ErrInvalidConfig)
	}
	if strings.HasPrefix(pathPart, "/") {
		return fmt.Errorf("%w: rootPath path must be relative (must not start with '/')", ErrInvalidConfig)
	}
	if strings.HasPrefix(pathPart, "-") {
		return fmt.Errorf("%w: rootPath path must not start with '-'", ErrInvalidConfig)
	}
	if strings.Contains(pathPart, "..") {
		return fmt.Errorf("%w: rootPath must not contain '..'", ErrInvalidConfig)
	}

	trimmed := strings.TrimRight(pathPart, "/")
	if trimmed == "" {
		return fmt.Errorf("%w: rootPath must include a non-empty folder path", ErrInvalidConfig)
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: rootPath contains invalid path segment %q", ErrInvalidConfig, seg)
		}
		if strings.HasPrefix(seg, "-") {
			return fmt.Errorf("%w: rootPath segment %q must not start with '-'", ErrInvalidConfig, seg)
		}
	}

	return nil
}

// ValidateScheduleTime checks HH:MM 24-hour time format.
func ValidateScheduleTime(raw string) error {
	raw = strings.TrimSpace(raw)
	if len(raw) != 5 || raw[2] != ':' {
		return fmt.Errorf("%w: scheduleTime must be in HH:MM format", ErrInvalidConfig)
	}
	hh, err1 := strconv.Atoi(raw[:2])
	mm, err2 := strconv.Atoi(raw[3:])
	if err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return fmt.Errorf("%w: scheduleTime %q is out of range (00:00-23:59)", ErrInvalidConfig, raw)
	}
	return nil
}

// ValidateBwLimit validates an rclone bandwidth limit string (empty means unlimited).
func ValidateBwLimit(raw string) error {
	if raw == "" {
		return nil
	}
	if strings.TrimSpace(raw) != raw {
		return fmt.Errorf("%w: hpBwLimit must not have leading or trailing spaces", ErrInvalidConfig)
	}
	if !bwLimitRe.MatchString(raw) {
		return fmt.Errorf("%w: invalid hpBwLimit %q (expected e.g. 2M, 500K, 10M, off)", ErrInvalidConfig, raw)
	}
	return nil
}

// ValidateWeeklyVerifyDay checks that day is a valid English weekday name.
func ValidateWeeklyVerifyDay(raw string) error {
	_, ok := parseWeekday(raw)
	if !ok {
		return fmt.Errorf("%w: invalid weeklyVerifyDay %q (expected Sunday..Saturday)", ErrInvalidConfig, raw)
	}
	return nil
}

func parseWeekday(raw string) (time.Weekday, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "sunday", "sun":
		return time.Sunday, true
	case "monday", "mon":
		return time.Monday, true
	case "tuesday", "tue":
		return time.Tuesday, true
	case "wednesday", "wed":
		return time.Wednesday, true
	case "thursday", "thu":
		return time.Thursday, true
	case "friday", "fri":
		return time.Friday, true
	case "saturday", "sat":
		return time.Saturday, true
	default:
		return time.Sunday, false
	}
}

// ValidateConfig validates all fields of a BackupConfig.
func ValidateConfig(cfg BackupConfig) error {
	if err := ValidateRootPath(cfg.RootPath); err != nil {
		return err
	}
	if err := ValidateScheduleTime(cfg.ScheduleTime); err != nil {
		return err
	}
	tz := strings.TrimSpace(cfg.Timezone)
	if tz == "" {
		return fmt.Errorf("%w: timezone is required", ErrInvalidConfig)
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return fmt.Errorf("%w: invalid timezone %q: %v", ErrInvalidConfig, tz, err)
	}
	if cfg.Retention.KeepDaily < 1 || cfg.Retention.KeepDaily > 365 {
		return fmt.Errorf("%w: retention.keepDaily must be between 1 and 365", ErrInvalidConfig)
	}
	if cfg.Retention.KeepWeekly < 0 || cfg.Retention.KeepWeekly > 104 {
		return fmt.Errorf("%w: retention.keepWeekly must be between 0 and 104", ErrInvalidConfig)
	}
	if cfg.Retention.KeepMonthly < 0 || cfg.Retention.KeepMonthly > 60 {
		return fmt.Errorf("%w: retention.keepMonthly must be between 0 and 60", ErrInvalidConfig)
	}
	if err := ValidateBwLimit(cfg.HPBwLimit); err != nil {
		return err
	}
	if err := ValidateWeeklyVerifyDay(cfg.WeeklyVerifyDay); err != nil {
		return err
	}
	for _, ex := range cfg.Excludes {
		if strings.ContainsAny(ex, "\x00\n\r") {
			return fmt.Errorf("%w: exclude pattern contains invalid control characters", ErrInvalidConfig)
		}
	}
	return nil
}

// KeyFingerprint returns a non-secret fingerprint ("sha256:" + first 16 hex chars of SHA-256).
func KeyFingerprint(password string) string {
	if password == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(password))
	return "sha256:" + hex.EncodeToString(sum[:])[:16]
}

// RepoURL constructs the restic rclone repository URL from rootPath.
func RepoURL(rootPath string) string {
	return "rclone:" + strings.TrimRight(strings.TrimSpace(rootPath), "/") + "/repo"
}

// ClusterStateRemotePath returns the rclone remote path for _cluster_state.json.
func ClusterStateRemotePath(rootPath string) string {
	return strings.TrimRight(strings.TrimSpace(rootPath), "/") + "/_cluster_state.json"
}

// LockRemotePath returns the rclone remote path for _backup.lock.
func LockRemotePath(rootPath string) string {
	return strings.TrimRight(strings.TrimSpace(rootPath), "/") + "/_backup.lock"
}

// RemoteName extracts `<remote>` from `<remote>:<path>`.
func RemoteName(rootPath string) string {
	idx := strings.IndexByte(rootPath, ':')
	if idx <= 0 {
		return ""
	}
	return rootPath[:idx]
}
