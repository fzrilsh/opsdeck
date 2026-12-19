package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/domain"
)

var validPGDBRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,63}$`)

type syncTargetMapping struct {
	Name           string
	DestDir        string
	AllowedSubdirs []string
}

type manifestFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Mode   uint32 `json:"mode,omitempty"`
	Mtime  int64  `json:"mtime"`
}

type manifestTarget struct {
	Name      string         `json:"name"`
	Available bool           `json:"available"`
	Error     string         `json:"error,omitempty"`
	Files     []manifestFile `json:"files"`
}

type syncManifest struct {
	GeneratedAt string                    `json:"generatedAt"`
	PGDatabases []string                  `json:"pgDatabases"`
	Targets     map[string]manifestTarget `json:"targets"`
}

func CheckSplitBrainGuard(srvDir string) (bool, string) {
	stateDir := filepath.Join(srvDir, "state")
	var active []string
	if _, err := os.Stat(filepath.Join(stateDir, "failover.active")); err == nil {
		active = append(active, "failover.active")
	}
	if _, err := os.Stat(filepath.Join(stateDir, "db-dirty.lock")); err == nil {
		active = append(active, "db-dirty.lock")
	}
	if len(active) == 0 {
		return false, ""
	}
	return true, "Sync skipped (anti split-brain guard active: " + strings.Join(active, ", ") + ")"
}

type SyncManager struct {
	cfg        HPConfig
	httpClient *http.Client

	mu        sync.Mutex
	running   bool
	state     domain.StandbySyncStatus
	statePath string
}

func NewSyncManager(cfg HPConfig, httpClient *http.Client) *SyncManager {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 2 * time.Minute}
	}
	sm := &SyncManager{
		cfg:        cfg,
		httpClient: httpClient,
		statePath:  filepath.Join(cfg.SrvDir, "state", "opsdeck-sync-status.json"),
		state: domain.StandbySyncStatus{
			State: "idle",
		},
	}
	sm.loadState()
	return sm
}

func (sm *SyncManager) loadState() {
	raw, err := os.ReadFile(sm.statePath)
	if err != nil {
		return
	}
	var saved domain.StandbySyncStatus
	if json.Unmarshal(raw, &saved) == nil {
		saved.Running = false
		if saved.State == "running" || saved.State == "" {
			saved.State = "idle"
		}
		sm.state = saved
	}
}

func (sm *SyncManager) saveStateLocked() {
	if err := os.MkdirAll(filepath.Dir(sm.statePath), 0o700); err != nil {
		return
	}
	raw, err := json.MarshalIndent(sm.state, "", "  ")
	if err != nil {
		return
	}
	tmp := sm.statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err == nil {
		_ = os.Rename(tmp, sm.statePath)
	}
}

func (sm *SyncManager) Status() domain.StandbySyncStatus {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	cp := sm.state
	if sm.state.Targets != nil {
		cp.Targets = append([]domain.StandbySyncTargetResult(nil), sm.state.Targets...)
	}
	if sm.state.PGDatabases != nil {
		cp.PGDatabases = append([]string(nil), sm.state.PGDatabases...)
	}
	return cp
}

func (sm *SyncManager) targetMappings() []syncTargetMapping {
	return []syncTargetMapping{
		{
			Name:    "portfolio_dist",
			DestDir: filepath.Join(sm.cfg.SrvDir, "apps", "portfolio", "dist"),
		},
		{
			Name:           "whanjir_state",
			DestDir:        filepath.Join(sm.cfg.SrvDir, "apps", "whanjir-backend", "data"),
			AllowedSubdirs: []string{"datasets", "outputs"},
		},
		{
			Name:           "pr_social",
			DestDir:        filepath.Join(sm.cfg.SrvDir, "backups", "pr-social-automation"),
			AllowedSubdirs: []string{"data", "profiles"},
		},
		{
			Name:    "infra",
			DestDir: filepath.Join(sm.cfg.SrvDir, "backups", "infra"),
		},
	}
}

func cleanSafeRelPath(raw string, allowedSubdirs []string) (string, bool) {
	if strings.Contains(raw, "\\") {
		return "", false
	}
	cleaned := strings.TrimPrefix(path.Clean("/"+raw), "/")
	if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "..") {
		return "", false
	}
	parts := strings.Split(cleaned, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", false
		}
	}
	if len(allowedSubdirs) > 0 {
		matched := false
		for _, sub := range allowedSubdirs {
			if parts[0] == sub && len(parts) >= 2 {
				matched = true
				break
			}
		}
		if !matched {
			return "", false
		}
	}
	return cleaned, true
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (sm *SyncManager) doAuthedGet(ctx context.Context, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if sm.cfg.AgentSecret != "" {
		req.Header.Set("Authorization", "Bearer "+sm.cfg.AgentSecret)
	}
	req.Header.Set("X-OpsDeck-Device-ID", sm.cfg.DeviceID)
	return sm.httpClient.Do(req)
}

func (sm *SyncManager) RunSync(ctx context.Context) domain.StandbySyncStatus {
	sm.mu.Lock()
	if sm.running {
		cur := sm.state
		sm.mu.Unlock()
		return cur
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	prevSuccess := sm.state.LastSuccessAt

	if blocked, reason := CheckSplitBrainGuard(sm.cfg.SrvDir); blocked {
		sm.state.Running = false
		sm.state.State = "skipped_guard"
		sm.state.LastAttemptAt = &nowStr
		sm.state.GuardReason = reason
		sm.state.Error = ""
		sm.state.LastSuccessAt = prevSuccess
		sm.saveStateLocked()
		res := sm.state
		sm.mu.Unlock()
		return res
	}

	sm.running = true
	sm.state.Running = true
	sm.state.State = "running"
	sm.state.LastAttemptAt = &nowStr
	sm.state.GuardReason = ""
	sm.state.Error = ""
	sm.saveStateLocked()
	sm.mu.Unlock()

	started := time.Now()
	result := sm.executeSync(ctx, prevSuccess)
	result.Running = false
	result.DurationMs = time.Since(started).Milliseconds()
	result.LastAttemptAt = &nowStr

	sm.mu.Lock()
	sm.running = false
	sm.state = result
	sm.saveStateLocked()
	sm.mu.Unlock()
	return result
}

func (sm *SyncManager) executeSync(ctx context.Context, prevSuccess *string) domain.StandbySyncStatus {
	out := domain.StandbySyncStatus{
		State:         "ok",
		LastSuccessAt: prevSuccess,
	}

	manifestURL := sm.cfg.HubHTTPURL + "/api/agent/sync/manifest"
	resp, err := sm.doAuthedGet(ctx, manifestURL)
	if err != nil {
		out.State = "error"
		out.Error = fmt.Sprintf("manifest fetch failed: %v", err)
		return out
	}
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	_ = resp.Body.Close()
	if rerr != nil {
		out.State = "error"
		out.Error = fmt.Sprintf("manifest read failed: %v", rerr)
		return out
	}
	if resp.StatusCode >= 400 {
		out.State = "error"
		out.Error = fmt.Sprintf("manifest HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		return out
	}

	var manifest syncManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		out.State = "error"
		out.Error = fmt.Sprintf("manifest decode failed: %v", err)
		return out
	}

	var errs []string
	for _, mapping := range sm.targetMappings() {
		if blocked, reason := CheckSplitBrainGuard(sm.cfg.SrvDir); blocked {
			out.State = "skipped_guard"
			out.GuardReason = reason
			out.Error = ""
			return out
		}
		mt, ok := manifest.Targets[mapping.Name]
		tr := domain.StandbySyncTargetResult{Name: mapping.Name}
		if !ok || !mt.Available {
			tr.Error = mt.Error
			if tr.Error == "" {
				tr.Error = "target unavailable on hub"
			}
			out.Targets = append(out.Targets, tr)
			continue
		}

		if err := os.MkdirAll(mapping.DestDir, 0o755); err != nil {
			tr.Error = err.Error()
			errs = append(errs, fmt.Sprintf("%s: %v", mapping.Name, err))
			out.Targets = append(out.Targets, tr)
			continue
		}

		for _, mf := range mt.Files {
			if ctx.Err() != nil {
				out.State = "error"
				out.Error = ctx.Err().Error()
				return out
			}
			if blocked, reason := CheckSplitBrainGuard(sm.cfg.SrvDir); blocked {
				out.State = "skipped_guard"
				out.GuardReason = reason
				out.Error = ""
				return out
			}
			rel, safe := cleanSafeRelPath(mf.Path, mapping.AllowedSubdirs)
			if !safe {
				continue
			}
			destPath := filepath.Join(mapping.DestDir, filepath.FromSlash(rel))
			if mf.SHA256 != "" {
				if localSum, serr := fileSHA256(destPath); serr == nil && strings.EqualFold(localSum, mf.SHA256) {
					tr.FilesSkipped++
					out.FilesSkipped++
					continue
				}
			}
			n, ferr := sm.downloadAndVerifyFile(ctx, mapping.Name, rel, destPath, mf.SHA256, mf.Mode)
			if ferr != nil {
				if blocked, reason := CheckSplitBrainGuard(sm.cfg.SrvDir); blocked {
					out.State = "skipped_guard"
					out.GuardReason = reason
					out.Error = ""
					return out
				}
				tr.Error = ferr.Error()
				errs = append(errs, fmt.Sprintf("%s/%s: %v", mapping.Name, rel, ferr))
				continue
			}
			tr.FilesUpdated++
			tr.BytesTransferred += n
			out.FilesUpdated++
			out.BytesTransferred += n
		}
		out.Targets = append(out.Targets, tr)
	}

	if len(manifest.PGDatabases) > 0 {
		pgRes := sm.syncPostgresDatabases(ctx, manifest.PGDatabases, &out)
		out.Targets = append(out.Targets, pgRes)
		if pgRes.Error != "" {
			errs = append(errs, "postgres: "+pgRes.Error)
		}
	}

	if out.State == "skipped_guard" {
		return out
	}

	if len(errs) > 0 {
		out.State = "partial"
		if out.FilesUpdated == 0 && len(out.PGDatabases) == 0 {
			out.State = "error"
		}
		out.Error = strings.Join(errs, "; ")
		return out
	}

	doneAt := time.Now().UTC().Format(time.RFC3339Nano)
	out.State = "ok"
	out.LastSuccessAt = &doneAt
	return out
}

func (sm *SyncManager) downloadAndVerifyFile(ctx context.Context, target, relPath, destPath, expectedSHA string, mode uint32) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return 0, err
	}

	q := url.Values{}
	q.Set("target", target)
	q.Set("path", relPath)
	fileURL := sm.cfg.HubHTTPURL + "/api/agent/sync/file?" + q.Encode()

	resp, err := sm.doAuthedGet(ctx, fileURL)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return 0, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	tmpPath := fmt.Sprintf("%s.tmp.%d", destPath, os.Getpid())
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}
	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(f, hasher), resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return 0, copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return 0, closeErr
	}

	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if expectedSHA != "" && !strings.EqualFold(actualSHA, expectedSHA) {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("sha256 mismatch: got %s want %s", actualSHA, expectedSHA)
	}

	// Re-check split-brain guard immediately before atomic replace.
	if blocked, reason := CheckSplitBrainGuard(sm.cfg.SrvDir); blocked {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("%s", reason)
	}

	if mode != 0 {
		_ = os.Chmod(tmpPath, os.FileMode(mode&0o777))
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	return written, nil
}

func (sm *SyncManager) syncPostgresDatabases(ctx context.Context, dbs []string, out *domain.StandbySyncStatus) domain.StandbySyncTargetResult {
	tr := domain.StandbySyncTargetResult{Name: "postgres"}
	pgDir := filepath.Join(sm.cfg.SrvDir, "backups", "postgres")
	if err := os.MkdirAll(pgDir, 0o700); err != nil {
		tr.Error = err.Error()
		return tr
	}

	var pgErrs []string
	for _, db := range dbs {
		db = strings.TrimSpace(db)
		if !validPGDBRe.MatchString(db) {
			continue
		}
		if blocked, reason := CheckSplitBrainGuard(sm.cfg.SrvDir); blocked {
			out.State = "skipped_guard"
			out.GuardReason = reason
			return tr
		}

		dumpURL := sm.cfg.HubHTTPURL + "/api/agent/sync/pgdump?db=" + url.QueryEscape(db)
		resp, err := sm.doAuthedGet(ctx, dumpURL)
		if err != nil {
			pgErrs = append(pgErrs, fmt.Sprintf("%s fetch: %v", db, err))
			continue
		}
		if resp.StatusCode >= 400 {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			_ = resp.Body.Close()
			pgErrs = append(pgErrs, fmt.Sprintf("%s HTTP %d: %s", db, resp.StatusCode, strings.TrimSpace(string(msg))))
			continue
		}

		finalDump := filepath.Join(pgDir, db+".dump")
		tmpDump := finalDump + ".tmp"
		f, err := os.OpenFile(tmpDump, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			_ = resp.Body.Close()
			pgErrs = append(pgErrs, fmt.Sprintf("%s open tmp: %v", db, err))
			continue
		}
		n, copyErr := io.Copy(f, resp.Body)
		closeErr := f.Close()
		_ = resp.Body.Close()
		if copyErr != nil || closeErr != nil {
			_ = os.Remove(tmpDump)
			pgErrs = append(pgErrs, fmt.Sprintf("%s write dump: %v", db, copyErr))
			continue
		}

		// Verify PostgreSQL custom dump magic bytes ("PGDMP").
		magic := make([]byte, 5)
		if rf, rerr := os.Open(tmpDump); rerr == nil {
			_, _ = io.ReadFull(rf, magic)
			_ = rf.Close()
		}
		if string(magic) != "PGDMP" {
			_ = os.Remove(tmpDump)
			pgErrs = append(pgErrs, fmt.Sprintf("%s invalid pg_dump header", db))
			continue
		}

		if blocked, reason := CheckSplitBrainGuard(sm.cfg.SrvDir); blocked {
			_ = os.Remove(tmpDump)
			out.State = "skipped_guard"
			out.GuardReason = reason
			return tr
		}
		if err := os.Rename(tmpDump, finalDump); err != nil {
			_ = os.Remove(tmpDump)
			pgErrs = append(pgErrs, fmt.Sprintf("%s rename dump: %v", db, err))
			continue
		}

		tr.FilesUpdated++
		tr.BytesTransferred += n
		out.FilesUpdated++
		out.BytesTransferred += n

		if blocked, reason := CheckSplitBrainGuard(sm.cfg.SrvDir); blocked {
			out.State = "skipped_guard"
			out.GuardReason = reason
			return tr
		}
		if err := sm.restoreLocalPGDump(ctx, db, finalDump); err != nil {
			pgErrs = append(pgErrs, fmt.Sprintf("%s restore: %v", db, err))
			continue
		}
		out.PGDatabases = append(out.PGDatabases, db)
	}

	if len(pgErrs) > 0 {
		tr.Error = strings.Join(pgErrs, "; ")
	}
	return tr
}

func (sm *SyncManager) pgBaseArgs() []string {
	args := []string{"-h", sm.cfg.PGHost, "-p", strconv.Itoa(sm.cfg.PGPort)}
	if sm.cfg.PGUser != "" {
		args = append(args, "-U", sm.cfg.PGUser)
	}
	return args
}

func (sm *SyncManager) restoreLocalPGDump(ctx context.Context, db, dumpPath string) error {
	rctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	// Ensure database exists locally before pg_restore.
	checkArgs := append(sm.pgBaseArgs(), "-d", "postgres", "-Atqc", fmt.Sprintf("SELECT 1 FROM pg_database WHERE datname = '%s';", db))
	checkOut, err := exec.CommandContext(rctx, "psql", checkArgs...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("psql check db: %w (%s)", err, strings.TrimSpace(string(checkOut)))
	}
	if strings.TrimSpace(string(checkOut)) != "1" {
		createArgs := append(sm.pgBaseArgs(), db)
		if cOut, cerr := exec.CommandContext(rctx, "createdb", createArgs...).CombinedOutput(); cerr != nil {
			return fmt.Errorf("createdb %s: %w (%s)", db, cerr, strings.TrimSpace(string(cOut)))
		}
	}

	restoreArgs := append(sm.pgBaseArgs(), "--clean", "--if-exists", "--no-owner", "--no-acl", "-d", db, dumpPath)
	var stderr bytes.Buffer
	cmd := exec.CommandContext(rctx, "pg_restore", restoreArgs...)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pg_restore: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
