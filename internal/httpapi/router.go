package httpapi

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	// Unauthenticated / Bearer-agent endpoints
	mux.HandleFunc("GET /api/agent/ws", s.hub.HandleWS)
	mux.HandleFunc("GET /api/agent/sync/manifest", s.handleAgentSyncManifest)
	mux.HandleFunc("GET /api/agent/sync/file", s.handleAgentSyncFile)
	mux.HandleFunc("GET /api/agent/sync/pgdump", s.handleAgentSyncPGDump)
	mux.HandleFunc("GET /api/agent/backup/config", s.handleAgentBackupConfig)
	mux.HandleFunc("GET /install/win", s.handleInstallWindows)
	mux.HandleFunc("GET /install/unix", s.handleInstallUnix)
	mux.HandleFunc("GET /downloads/agent/{os}/{arch}", s.handleDownloadAgentBinary)
	mux.HandleFunc("POST /api/enroll/exchange", s.handleEnrollExchange)
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/auth/status", s.handleAuthStatus)
	mux.Handle("POST /api/auth/login", http.HandlerFunc(s.handleAuthLogin))
	mux.Handle("POST /api/auth/logout", http.HandlerFunc(s.handleAuthLogout))

	authWrap := func(fn http.HandlerFunc) http.Handler {
		return s.authMgr.RequireAuth(fn)
	}

	// Authenticated API endpoints
	mux.Handle("POST /api/auth/change-pin", authWrap(s.handleAuthChangePin))
	mux.Handle("GET /api/overview", authWrap(s.handleOverview))
	mux.Handle("GET /api/local/host", authWrap(s.handleLocalHost))
	mux.Handle("GET /api/local/docker", authWrap(s.handleLocalDocker))
	mux.Handle("POST /api/local/docker/{name}/{action}", authWrap(s.handleLocalDockerAction))
	mux.Handle("GET /api/local/docker/{name}/logs", authWrap(s.handleLocalDockerLogs))
	mux.Handle("GET /api/local/vnc/status", authWrap(s.handleLocalVNCStatus))
	mux.Handle("GET /ws/local/vnc", authWrap(s.handleLocalVNCWS))

	mux.Handle("GET /api/remote/neolite", authWrap(s.handleRemoteNeolite))
	mux.Handle("POST /api/remote/neolite/docker/{name}/{action}", authWrap(s.handleRemoteDockerAction))
	mux.Handle("GET /api/remote/neolite/docker/{name}/logs", authWrap(s.handleRemoteDockerLogs))
	mux.Handle("GET /api/remote/neolite/services/{id}/logs", authWrap(s.handleRemoteHostServiceLogs))
	mux.Handle("GET /api/remote/neolite/terminal/status", authWrap(s.handleRemoteTerminalStatus))
	mux.Handle("GET /ws/remote/neolite/terminal", authWrap(s.handleRemoteTerminalWS))

	mux.Handle("GET /api/standby/{deviceId}", authWrap(s.handleStandbyInfo))
	mux.Handle("POST /api/standby/{deviceId}/sync", authWrap(s.handleStandbySync))

	mux.Handle("GET /api/backup/status", authWrap(s.handleBackupStatus))
	mux.Handle("PUT /api/backup/config", authWrap(s.handleBackupConfigUpdate))
	mux.Handle("POST /api/backup/test", authWrap(s.handleBackupTest))
	mux.Handle("POST /api/backup/init", authWrap(s.handleBackupInit))
	mux.Handle("POST /api/backup/run", authWrap(s.handleBackupRun))
	mux.Handle("POST /api/backup/verify", authWrap(s.handleBackupVerify))
	mux.Handle("POST /api/backup/prune", authWrap(s.handleBackupPrune))
	mux.Handle("GET /api/backup/snapshots", authWrap(s.handleBackupSnapshots))
	mux.Handle("POST /api/backup/recovery-kit", authWrap(s.handleBackupRecoveryKit))

	mux.Handle("GET /api/github", authWrap(s.handleGitHub))
	mux.Handle("GET /api/ports", authWrap(s.handlePorts))

	// Unified Multi-Device API
	mux.Handle("GET /api/devices", authWrap(s.handleListDevices))
	mux.Handle("POST /api/devices", authWrap(s.handleCreateDevice))
	mux.Handle("GET /api/devices/{id}", authWrap(s.handleGetDevice))
	mux.Handle("PATCH /api/devices/{id}", authWrap(s.handlePatchDevice))
	mux.Handle("DELETE /api/devices/{id}", authWrap(s.handleDeleteDevice))
	mux.Handle("POST /api/devices/{id}/rotate-token", authWrap(s.handleRotateDeviceToken))
	mux.Handle("POST /api/devices/{id}/revoke-token", authWrap(s.handleRevokeDeviceToken))
	mux.Handle("POST /api/devices/{id}/docker/{name}/{action}", authWrap(s.handleDeviceDockerAction))
	mux.Handle("GET /api/devices/{id}/docker/{name}/logs", authWrap(s.handleDeviceDockerLogs))
	mux.Handle("GET /api/devices/{id}/services/{serviceId}/logs", authWrap(s.handleDeviceServiceLogs))
	mux.Handle("GET /api/devices/{id}/vnc/status", authWrap(s.handleDeviceVNCStatus))
	mux.Handle("GET /ws/devices/{id}/vnc", authWrap(s.handleDeviceVNCWS))
	mux.Handle("GET /api/devices/{id}/terminal/status", authWrap(s.handleDeviceTerminalStatus))
	mux.Handle("GET /ws/devices/{id}/terminal", authWrap(s.handleDeviceTerminalWS))

	mux.Handle("GET /api/integrations/pr-automation", authWrap(s.handleIntegrationsPrGet))
	mux.Handle("PUT /api/integrations/pr-automation", authWrap(s.handleIntegrationsPrPut))

	mux.Handle("GET /api/pr-automation/summary", authWrap(s.handlePrSummary))
	mux.Handle("POST /api/pr-automation/login", authWrap(s.handlePrLogin))
	mux.Handle("POST /api/pr-automation/bot/{action}", authWrap(s.handlePrBotControl))
	mux.Handle("POST /api/pr-automation/surf/{action}", authWrap(s.handlePrSurfControl))
	mux.Handle("GET /api/pr-automation/logs", authWrap(s.handlePrLogs))

	mux.Handle("GET /api/push/config", authWrap(s.handlePushConfig))
	mux.Handle("POST /api/push/subscribe", authWrap(s.handlePushSubscribe))
	mux.Handle("POST /api/push/unsubscribe", authWrap(s.handlePushUnsubscribe))
	mux.Handle("POST /api/push/test", authWrap(s.handlePushTest))

	if s.agentHandler != nil {
		s.agentHandler.RegisterRoutes(mux, authWrap)
	}

	// Any unmatched /api/* requires auth and returns JSON 404
	mux.Handle("/api/", authWrap(func(w http.ResponseWriter, _ *http.Request) {
		writeErr(w, http.StatusNotFound, "API endpoint not found")
	}))

	// Static SPA files
	mux.HandleFunc("/", s.serveSPA)
	return mux
}

func (s *Server) serveSPA(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	cleaned := path.Clean("/" + r.URL.Path)
	rel := strings.TrimPrefix(cleaned, "/")
	if rel == "" {
		rel = "index.html"
	}

	target := filepath.Join(s.cfg.ClientDistDir, filepath.FromSlash(rel))
	if info, err := os.Stat(target); err == nil && !info.IsDir() {
		if strings.HasPrefix(rel, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		http.ServeFile(w, r, target)
		return
	}

	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, filepath.Join(s.cfg.ClientDistDir, "index.html"))
}
