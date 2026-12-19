package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"opsdeck/internal/agenthub"
)

var validPGDBNameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,63}$`)

type SyncManifestFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Mode   uint32 `json:"mode,omitempty"`
	Mtime  int64  `json:"mtime"`
}

type SyncManifestTarget struct {
	Name      string             `json:"name"`
	Available bool               `json:"available"`
	Error     string             `json:"error,omitempty"`
	Files     []SyncManifestFile `json:"files"`
}

type SyncManifestResponse struct {
	GeneratedAt string                        `json:"generatedAt"`
	PGDatabases []string                      `json:"pgDatabases"`
	Targets     map[string]SyncManifestTarget `json:"targets"`
}

type syncRootSpec struct {
	Name           string
	RootDir        string
	AllowedSubdirs []string
	ExcludeNames   map[string]bool
}

func translateDeployHostPath(raw string) string {
	cleaned := filepath.Clean(strings.TrimSpace(raw))
	if cleaned == "" {
		return ""
	}
	const deployHome = "/home/deploy"
	const hostFSMount = "/host-fs/home-deploy"
	if cleaned == deployHome || strings.HasPrefix(cleaned, deployHome+"/") {
		if info, err := os.Stat(hostFSMount); err == nil && info.IsDir() {
			rel := strings.TrimPrefix(cleaned, deployHome)
			return filepath.Join(hostFSMount, rel)
		}
	}
	return cleaned
}

func firstExistingDir(candidates ...string) string {
	for _, raw := range candidates {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		mapped := translateDeployHostPath(raw)
		if info, err := os.Stat(mapped); err == nil && info.IsDir() {
			return mapped
		}
	}
	return ""
}

func (s *Server) discoverContainerMountRoot(ctx context.Context, containerName string, destCandidates ...string) string {
	if s.remoteDocker == nil {
		return ""
	}
	mounts, err := s.remoteDocker.ContainerMounts(ctx, containerName)
	if err != nil || len(mounts) == 0 {
		return ""
	}
	for _, dst := range destCandidates {
		if src := mounts[dst]; src != "" {
			mapped := translateDeployHostPath(src)
			if info, serr := os.Stat(mapped); serr == nil && info.IsDir() {
				return mapped
			}
		}
	}
	return ""
}

func (s *Server) resolveSyncRoots(ctx context.Context) map[string]syncRootSpec {
	portfolioDir := firstExistingDir(
		s.cfg.SyncPortfolioDir,
		s.discoverContainerMountRoot(ctx, "infra-portfolio-1", "/usr/share/nginx/html", "/app/dist"),
		"/home/deploy/services/portfolio/dist",
		"/home/deploy/services/infra/portfolio/dist",
		"/home/deploy/portfolio/dist",
	)

	datasetsMount := s.discoverContainerMountRoot(ctx, "infra-whanjir-backend-1", "/app/data/datasets")
	whanjirMountParent := ""
	if datasetsMount != "" {
		whanjirMountParent = filepath.Dir(datasetsMount)
	}
	whanjirDir := firstExistingDir(
		s.cfg.SyncWhanjirDir,
		whanjirMountParent,
		s.discoverContainerMountRoot(ctx, "infra-whanjir-backend-1", "/app/data", "/data"),
		"/home/deploy/whanjir-backend-state",
		"/home/deploy/services/whanjir-backend/data",
		"/home/deploy/services/infra/whanjir-backend/data",
		"/home/deploy/whanjir-backend/data",
	)

	prSocialDir := firstExistingDir(
		s.cfg.SyncPrSocialDir,
		s.discoverContainerMountRoot(ctx, "infra-pr-social-automation-1", "/app"),
		"/home/deploy/services/pr-social-automation",
		"/home/deploy/services/pr.social-automation",
		"/home/deploy/services/infra/pr-social-automation",
	)

	infraDir := firstExistingDir(
		s.cfg.SyncInfraDir,
		"/home/deploy/services/infra",
		"/home/deploy/infra",
	)

	return map[string]syncRootSpec{
		"portfolio_dist": {
			Name:    "portfolio_dist",
			RootDir: portfolioDir,
		},
		"whanjir_state": {
			Name:           "whanjir_state",
			RootDir:        whanjirDir,
			AllowedSubdirs: []string{"datasets", "outputs"},
		},
		"pr_social": {
			Name:           "pr_social",
			RootDir:        prSocialDir,
			AllowedSubdirs: []string{"data", "profiles"},
			ExcludeNames: map[string]bool{
				"Cache":                          true,
				"Code Cache":                     true,
				"GPUCache":                       true,
				"GPUPersistentCache":             true,
				"GrShaderCache":                  true,
				"ShaderCache":                    true,
				"DawnGraphiteCache":              true,
				"DawnWebGPUCache":                true,
				"Crashpad":                       true,
				"BrowserMetrics":                 true,
				"component_crx_cache":            true,
				"extensions_crx_cache":           true,
				"optimization_guide_model_store": true,
				"WasmTtsEngine":                  true,
				"SingletonLock":                  true,
				"SingletonCookie":                true,
				"SingletonSocket":                true,
			},
		},
		"infra": {
			Name:    "infra",
			RootDir: infraDir,
			ExcludeNames: map[string]bool{
				".git":          true,
				"node_modules":  true,
				"pgdata":        true,
				"postgres-data": true,
				"logs":          true,
				"data":          false,
			},
		},
	}
}

func isAllowedRelativePath(spec syncRootSpec, relSlash string) bool {
	if relSlash == "" || relSlash == "." || strings.HasPrefix(relSlash, "/") || strings.HasPrefix(relSlash, "..") {
		return false
	}
	parts := strings.Split(relSlash, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return false
		}
		if spec.ExcludeNames != nil && spec.ExcludeNames[p] {
			return false
		}
	}
	base := parts[len(parts)-1]
	if strings.HasSuffix(base, ".sock") || strings.HasSuffix(base, ".pid") || strings.HasSuffix(base, ".lock") {
		return false
	}
	if len(spec.AllowedSubdirs) == 0 {
		return true
	}
	for _, sub := range spec.AllowedSubdirs {
		if parts[0] == sub && len(parts) >= 2 {
			return true
		}
	}
	return false
}

func hashFileSHA256(p string) (string, error) {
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

func walkSyncTarget(spec syncRootSpec) SyncManifestTarget {
	target := SyncManifestTarget{
		Name:  spec.Name,
		Files: make([]SyncManifestFile, 0),
	}
	if spec.RootDir == "" {
		target.Error = "source directory not found on hub"
		return target
	}
	info, err := os.Stat(spec.RootDir)
	if err != nil || !info.IsDir() {
		target.Error = "source directory unavailable"
		return target
	}
	target.Available = true

	var walkRoots []string
	if len(spec.AllowedSubdirs) > 0 {
		for _, sub := range spec.AllowedSubdirs {
			subPath := filepath.Join(spec.RootDir, sub)
			if st, serr := os.Stat(subPath); serr == nil && st.IsDir() {
				walkRoots = append(walkRoots, subPath)
			}
		}
	} else {
		walkRoots = []string{spec.RootDir}
	}

	for _, startDir := range walkRoots {
		_ = filepath.WalkDir(startDir, func(fullPath string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			name := d.Name()
			if d.IsDir() {
				if spec.ExcludeNames != nil && spec.ExcludeNames[name] {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 || !d.Type().IsRegular() {
				return nil
			}
			relNative, err := filepath.Rel(spec.RootDir, fullPath)
			if err != nil {
				return nil
			}
			relSlash := filepath.ToSlash(relNative)
			if !isAllowedRelativePath(spec, relSlash) {
				return nil
			}
			fi, err := d.Info()
			if err != nil || !fi.Mode().IsRegular() {
				return nil
			}
			sum, err := hashFileSHA256(fullPath)
			if err != nil {
				return nil
			}
			target.Files = append(target.Files, SyncManifestFile{
				Path:   relSlash,
				Size:   fi.Size(),
				SHA256: sum,
				Mode:   uint32(fi.Mode().Perm()),
				Mtime:  fi.ModTime().UTC().Unix(),
			})
			return nil
		})
	}

	sort.Slice(target.Files, func(i, j int) bool {
		return target.Files[i].Path < target.Files[j].Path
	})
	return target
}

func (s *Server) resolvePostgresUser(ctx context.Context, pgContainer string) string {
	if pgUser := strings.TrimSpace(s.cfg.SyncPostgresUser); pgUser != "" {
		return pgUser
	}
	if s.remoteDocker != nil {
		if env, err := s.remoteDocker.ContainerEnv(ctx, pgContainer); err == nil {
			if pgUser := strings.TrimSpace(env["POSTGRES_USER"]); pgUser != "" {
				return pgUser
			}
		}
	}
	return "postgres"
}

func (s *Server) resolvePostgresDatabases(ctx context.Context) []string {
	if raw := strings.TrimSpace(s.cfg.SyncPostgresDBs); raw != "" {
		var out []string
		for _, part := range strings.Split(raw, ",") {
			db := strings.TrimSpace(part)
			if validPGDBNameRe.MatchString(db) {
				out = append(out, db)
			}
		}
		sort.Strings(out)
		return out
	}
	if s.remoteDocker == nil {
		return nil
	}
	pgContainer := strings.TrimSpace(s.cfg.SyncPostgresContainer)
	if pgContainer == "" {
		pgContainer = "infra-postgres-1"
	}
	pgUser := s.resolvePostgresUser(ctx, pgContainer)
	var stdout, stderr bytes.Buffer
	err := s.remoteDocker.ExecStream(ctx, pgContainer, []string{
		"psql", "-U", pgUser, "-d", "postgres", "-Atc",
		"SELECT datname FROM pg_database WHERE datistemplate = false AND datname <> 'postgres' ORDER BY datname;",
	}, &stdout, &stderr)
	if err != nil {
		return nil
	}
	var dbs []string
	for _, line := range strings.Split(stdout.String(), "\n") {
		db := strings.TrimSpace(line)
		if validPGDBNameRe.MatchString(db) {
			dbs = append(dbs, db)
		}
	}
	return dbs
}

func (s *Server) handleAgentSyncManifest(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil || !s.hub.VerifyAgentRequest(r) {
		writeErr(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	ctx := r.Context()
	roots := s.resolveSyncRoots(ctx)
	targets := make(map[string]SyncManifestTarget, len(roots))
	for name, spec := range roots {
		targets[name] = walkSyncTarget(spec)
	}
	pgDBs := s.resolvePostgresDatabases(ctx)

	writeJSON(w, http.StatusOK, SyncManifestResponse{
		GeneratedAt: time.Now().UTC().Format(time.RFC3339Nano),
		PGDatabases: pgDBs,
		Targets:     targets,
	})
}

func (s *Server) handleAgentSyncFile(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil || !s.hub.VerifyAgentRequest(r) {
		writeErr(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	targetName := strings.TrimSpace(r.URL.Query().Get("target"))
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))

	roots := s.resolveSyncRoots(r.Context())
	spec, ok := roots[targetName]
	if !ok || spec.RootDir == "" {
		writeErr(w, http.StatusNotFound, "Sync target not found")
		return
	}

	cleanedSlash := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(rawPath, "\\", "/")), "/")
	if !isAllowedRelativePath(spec, cleanedSlash) {
		writeErr(w, http.StatusBadRequest, "Invalid or forbidden relative path")
		return
	}

	rootAbs, err := filepath.EvalSymlinks(spec.RootDir)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Sync root unavailable")
		return
	}
	fullPath := filepath.Join(rootAbs, filepath.FromSlash(cleanedSlash))
	resolvedPath, err := filepath.EvalSymlinks(fullPath)
	if err != nil {
		writeErr(w, http.StatusNotFound, "File not found")
		return
	}
	if resolvedPath != rootAbs && !strings.HasPrefix(resolvedPath, rootAbs+string(filepath.Separator)) {
		writeErr(w, http.StatusForbidden, "Path escapes sync root")
		return
	}
	fi, err := os.Stat(resolvedPath)
	if err != nil || !fi.Mode().IsRegular() {
		writeErr(w, http.StatusNotFound, "File not found")
		return
	}
	sum, err := hashFileSHA256(resolvedPath)
	if err == nil {
		w.Header().Set("X-Content-SHA256", sum)
	}
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, resolvedPath)
}

type preCheckResponseWriter struct {
	w           http.ResponseWriter
	wroteHeader bool
	buf         bytes.Buffer
}

func (p *preCheckResponseWriter) Write(b []byte) (int, error) {
	if !p.wroteHeader {
		p.buf.Write(b)
		if p.buf.Len() < 64 {
			return len(b), nil
		}
		p.flushHeader()
	}
	return p.w.Write(b)
}

func (p *preCheckResponseWriter) flushHeader() {
	if p.wroteHeader {
		return
	}
	p.wroteHeader = true
	p.w.Header().Set("Content-Type", "application/octet-stream")
	p.w.Header().Set("Cache-Control", "no-store")
	p.w.WriteHeader(http.StatusOK)
	if p.buf.Len() > 0 {
		_, _ = p.w.Write(p.buf.Bytes())
		p.buf.Reset()
	}
}

func (s *Server) handleAgentSyncPGDump(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil || !s.hub.VerifyAgentRequest(r) {
		writeErr(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	dbName := strings.TrimSpace(r.URL.Query().Get("db"))
	if !validPGDBNameRe.MatchString(dbName) {
		writeErr(w, http.StatusBadRequest, "Invalid database name")
		return
	}
	if s.remoteDocker == nil {
		writeErr(w, http.StatusServiceUnavailable, "Docker client unavailable")
		return
	}

	pgContainer := strings.TrimSpace(s.cfg.SyncPostgresContainer)
	if pgContainer == "" {
		pgContainer = "infra-postgres-1"
	}
	pgUser := s.resolvePostgresUser(r.Context(), pgContainer)

	pw := &preCheckResponseWriter{w: w}
	var errBuf bytes.Buffer
	err := s.remoteDocker.ExecStream(r.Context(), pgContainer, []string{
		"pg_dump", "-Fc", "--no-owner", "--no-acl", "-U", pgUser, dbName,
	}, pw, &errBuf)
	if err != nil {
		if !pw.wroteHeader {
			detail := strings.TrimSpace(errBuf.String())
			if detail == "" {
				detail = err.Error()
			}
			writeErr(w, http.StatusBadGateway, fmt.Sprintf("pg_dump failed for %s: %s", dbName, detail))
		}
		return
	}
	pw.flushHeader()
}

func (s *Server) handleStandbyInfo(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("deviceId"))
	if deviceID == "" {
		deviceID = agenthub.DefaultStandbyDeviceID
	}
	if forceRefresh(r) && s.hub != nil && s.hub.DeviceStatus(deviceID).Connected {
		_, _ = s.hub.SendCommandToDevice(deviceID, agenthub.CommandPayload{Kind: "refresh"}, 6*time.Second)
	}
	if s.hub == nil {
		writeErr(w, http.StatusServiceUnavailable, "Agent hub unavailable")
		return
	}
	writeJSON(w, http.StatusOK, s.hub.StandbyInfo(deviceID))
}

func (s *Server) handleStandbySync(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("deviceId"))
	if deviceID == "" {
		deviceID = agenthub.DefaultStandbyDeviceID
	}
	if s.hub == nil || !s.hub.DeviceStatus(deviceID).Connected {
		writeErr(w, http.StatusServiceUnavailable, fmt.Sprintf("Standby agent %q is currently offline.", deviceID))
		return
	}
	raw, err := s.hub.SendCommandToDevice(deviceID, agenthub.CommandPayload{Kind: "sync_now"}, 15*time.Second)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	var parsed json.RawMessage
	if json.Unmarshal(raw, &parsed) == nil && len(parsed) > 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"result": parsed,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
