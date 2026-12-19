package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/agent"
	"opsdeck/internal/agenthub"
	"opsdeck/internal/alerts"
	"opsdeck/internal/auth"
	"opsdeck/internal/backup"
	"opsdeck/internal/cache"
	"opsdeck/internal/config"
	"opsdeck/internal/db"
	"opsdeck/internal/devices"
	"opsdeck/internal/docker"
	"opsdeck/internal/domain"
	"opsdeck/internal/github"
	"opsdeck/internal/host"
	"opsdeck/internal/ports"
	"opsdeck/internal/prbot"
	"opsdeck/internal/push"
)

type Server struct {
	cfg          config.ServerConfig
	store        *cache.Store
	authMgr      *auth.Manager
	hub          *agenthub.Hub
	devStore     *devices.Store
	pgDB         *db.DB
	remoteDocker *docker.Client
	ghClient     *github.Client
	prClient     *prbot.Client
	pushMgr      *push.Manager
	agentHandler *agent.Handler
	backupMgr    *backup.Manager

	devMu        sync.Mutex
	enrollMu     sync.RWMutex
	issuedEnroll map[string]time.Time
}

func NewServer(
	cfg config.ServerConfig,
	store *cache.Store,
	authMgr *auth.Manager,
	hub *agenthub.Hub,
	remoteDocker *docker.Client,
	ghClient *github.Client,
	prClient *prbot.Client,
	pushMgr *push.Manager,
	agentHandler *agent.Handler,
	backupMgr *backup.Manager,
) *Server {
	return &Server{
		cfg:          cfg,
		store:        store,
		authMgr:      authMgr,
		hub:          hub,
		remoteDocker: remoteDocker,
		ghClient:     ghClient,
		prClient:     prClient,
		pushMgr:      pushMgr,
		agentHandler: agentHandler,
		backupMgr:    backupMgr,
		issuedEnroll: make(map[string]time.Time),
	}
}

func (s *Server) SetDeviceStore(devStore *devices.Store, pgDB *db.DB) {
	s.devMu.Lock()
	s.devStore = devStore
	s.pgDB = pgDB
	s.devMu.Unlock()
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	}
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func readJSONBody(w http.ResponseWriter, r *http.Request, dest any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dest)
}

func forceRefresh(r *http.Request) bool {
	v := r.URL.Query().Get("refresh")
	return v == "1" || v == "true"
}

func offlineLocalDocker(lastSeenAt *string) domain.DockerInventory {
	errMsg := "MacBook agent has not connected yet."
	if lastSeenAt != nil && *lastSeenAt != "" {
		if t, err := time.Parse(time.RFC3339Nano, *lastSeenAt); err == nil {
			errMsg = "MacBook agent is offline (last seen " + t.Local().Format("2006-01-02 15:04:05") + ")."
		} else {
			errMsg = "MacBook agent is offline (last seen " + *lastSeenAt + ")."
		}
	}
	return domain.DockerInventory{
		Target:       "local",
		Reachable:    false,
		Error:        &errMsg,
		Containers:   make([]domain.DockerContainerInfo, 0),
		RunningCount: 0,
		TotalCount:   0,
		CollectedAt:  time.Now().UTC().Format(time.RFC3339Nano),
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	status := s.hub.Status()
	standbyStatus := s.hub.DeviceStatus(agenthub.DefaultStandbyDeviceID)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"service":      "opsdeck",
		"mode":         s.cfg.Mode,
		"macAgent":     status,
		"standbyAgent": standbyStatus,
		"timestamp":    time.Now().UTC().Format(time.RFC3339Nano),
	})
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{
		"authenticated": s.authMgr.IsAuthenticated(r),
	})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	ip := auth.ClientIP(r)
	allowed, retryAfter := s.authMgr.CheckRateLimit(ip)
	if !allowed {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":         "Too many failed attempts. Retry in " + strconv.Itoa(retryAfter) + "s.",
			"retryAfterSec": retryAfter,
		})
		return
	}

	var body struct {
		Pin string `json:"pin"`
	}
	if err := readJSONBody(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	pin := strings.TrimSpace(body.Pin)
	if pin == "" || !s.authMgr.VerifyPin(pin) {
		s.authMgr.RecordFailedAttempt(ip)
		writeErr(w, http.StatusUnauthorized, "Invalid access PIN.")
		return
	}

	s.authMgr.ClearAttempts(ip)
	token, err := s.authMgr.CreateSessionToken()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to issue session token.")
		return
	}
	auth.SetSessionCookie(w, r, token)
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": true})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, _ *http.Request) {
	auth.ClearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": false})
}

func (s *Server) handleAuthChangePin(w http.ResponseWriter, r *http.Request) {
	ip := auth.ClientIP(r)
	allowed, retryAfter := s.authMgr.CheckRateLimit(ip)
	if !allowed {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":         "Too many failed attempts. Retry in " + strconv.Itoa(retryAfter) + "s.",
			"retryAfterSec": retryAfter,
		})
		return
	}

	var body struct {
		CurrentPin string `json:"currentPin"`
		NewPin     string `json:"newPin"`
		ConfirmPin string `json:"confirmPin"`
	}
	if err := readJSONBody(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}

	currentPin := strings.TrimSpace(body.CurrentPin)
	newPin := strings.TrimSpace(body.NewPin)
	confirmPin := strings.TrimSpace(body.ConfirmPin)
	if currentPin == "" || newPin == "" || confirmPin == "" {
		writeErr(w, http.StatusBadRequest, "Current PIN, new PIN, and confirmation are required.")
		return
	}
	if newPin != confirmPin {
		writeErr(w, http.StatusBadRequest, "New PIN and confirmation do not match.")
		return
	}

	if err := s.authMgr.ChangePin(currentPin, newPin); err != nil {
		switch {
		case errors.Is(err, auth.ErrInvalidCurrentPin):
			s.authMgr.RecordFailedAttempt(ip)
			writeErr(w, http.StatusUnauthorized, "Current PIN is incorrect.")
		case errors.Is(err, auth.ErrInvalidNewPin):
			writeErr(w, http.StatusBadRequest, "New PIN must be 4 to 12 digits.")
		case errors.Is(err, auth.ErrSamePin):
			writeErr(w, http.StatusBadRequest, "New PIN must be different from current PIN.")
		default:
			writeErr(w, http.StatusInternalServerError, "Failed to save updated PIN.")
		}
		return
	}

	s.authMgr.ClearAttempts(ip)
	token, err := s.authMgr.CreateSessionToken()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "PIN updated, but failed to issue session token.")
		return
	}
	auth.SetSessionCookie(w, r, token)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "PIN updated. Other active sessions were signed out.",
	})
}

func (s *Server) refreshMacAgentIfRequested(r *http.Request) domain.MacAgentStatus {
	status := s.hub.Status()
	if forceRefresh(r) && status.Connected {
		_, _ = s.hub.SendCommand(agenthub.CommandPayload{Kind: "refresh"}, 6*time.Second)
		status = s.hub.Status()
	}
	return status
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	refresh := forceRefresh(r)

	var (
		remote        domain.RemoteServerInfo
		ghSummary     domain.GitHubSummary
		prSummary     domain.PrAutomationSummary
		standbyInfo   domain.StandbyDeviceInfo
		backupSummary *domain.BackupOverviewSummary
		backupStatus  *backup.BackupStatusView
	)

	var wg sync.WaitGroup
	wg.Add(5)
	go func() {
		defer wg.Done()
		s.refreshMacAgentIfRequested(r)
	}()
	go func() {
		defer wg.Done()
		remote, _ = cache.Get(s.store, "remote:neolite", 8*time.Second, refresh, func() (domain.RemoteServerInfo, error) {
			return host.CollectNeoliteLocal(ctx, s.remoteDocker, s.cfg.SSHHost, s.cfg.SSHPort), nil
		})
	}()
	go func() {
		defer wg.Done()
		if s.ghClient == nil {
			return
		}
		ghSummary, _ = cache.Get(s.store, "github:summary", 45*time.Second, refresh, func() (domain.GitHubSummary, error) {
			return s.ghClient.Collect(ctx), nil
		})
	}()
	go func() {
		defer wg.Done()
		if s.prClient == nil {
			return
		}
		if !s.prClient.IsEnabled() {
			cfg := s.prClient.GetConfig()
			prSummary = domain.PrAutomationSummary{
				Enabled:     false,
				Reachable:   false,
				BaseURL:     cfg.PublicURL,
				Status:      json.RawMessage("null"),
				Insights:    json.RawMessage("null"),
				Version:     json.RawMessage("null"),
				RecentLogs:  make([]domain.PrLogEntry, 0),
				CollectedAt: time.Now().UTC().Format(time.RFC3339Nano),
			}
			return
		}
		prSummary, _ = cache.Get(s.store, "pr:summary", 10*time.Second, refresh, func() (domain.PrAutomationSummary, error) {
			sum := s.prClient.CollectSummary(ctx, refresh)
			sum.Enabled = true
			return sum, nil
		})
		prSummary.Enabled = true
	}()
	go func() {
		defer wg.Done()
		if refresh && s.hub.DeviceStatus(agenthub.DefaultStandbyDeviceID).Connected {
			_, _ = s.hub.SendCommandToDevice(agenthub.DefaultStandbyDeviceID, agenthub.CommandPayload{Kind: "refresh"}, 4*time.Second)
		}
		standbyInfo = s.hub.StandbyInfo(agenthub.DefaultStandbyDeviceID)
	}()
	if s.backupMgr != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			st := s.backupMgr.Status(bCtx)
			backupStatus = &st
			sum := &domain.BackupOverviewSummary{
				Enabled:               st.Config.Enabled,
				RootPath:              st.Config.RootPath,
				SLAOverdue:            st.SLAOverdue,
				RecoveryKeyDownloaded: st.RecoveryKeyDownloaded,
				PipelineState:         st.Pipeline.State,
				Running:               st.Pipeline.Running,
			}
			if st.ClusterState != nil {
				if st.ClusterState.LastSuccessAt != "" {
					last := st.ClusterState.LastSuccessAt
					sum.LastSuccessAt = &last
				}
				sum.LastRunner = st.ClusterState.LastRunner
				sum.SnapshotID = st.ClusterState.SnapshotID
			}
			backupSummary = sum
		}()
	}
	wg.Wait()

	macStatus := s.hub.Status()
	snap := s.hub.Snapshot()

	localDocker := offlineLocalDocker(macStatus.LastSeenAt)
	if snap.Docker != nil {
		localDocker = *snap.Docker
	}

	portList := snap.Ports
	if len(portList) == 0 {
		portList = ports.BuildRegistry(localDocker)
	}

	var prArg *domain.PrAutomationSummary
	if prSummary.Enabled {
		prArg = &prSummary
	}

	devicesList := s.buildManagedDevices(ctx, &remote, refresh)
	hubID := s.hubDeviceID()

	var alertList []domain.AlertItem
	if len(devicesList) > 0 {
		alertList = alerts.ComputeForDevices(devicesList, prArg)
	} else {
		alertList = alerts.Compute(snap.Host, &localDocker, &remote, prArg, macStatus.Connected)
	}
	if backupStatus != nil {
		if backupStatus.SLAOverdue {
			detail := "No successful offsite backup has been recorded yet."
			if backupStatus.HoursSinceLastSuccess != nil {
				detail = fmt.Sprintf("Last successful offsite backup was %.1f hours ago (SLA threshold: 36h).", *backupStatus.HoursSinceLastSuccess)
			}
			alertList = append(alertList, domain.AlertItem{
				ID:       "backup-sla-overdue",
				Severity: "critical",
				Source:   "backup",
				Title:    "Offsite backup SLA overdue (>36h)",
				Detail:   detail,
			})
		}
		if backupStatus.Pipeline.State == backup.StateFailed && backupStatus.Pipeline.Error != "" {
			alertList = append(alertList, domain.AlertItem{
				ID:       "backup-failed",
				Severity: "critical",
				Source:   "backup",
				Title:    "Last offsite backup run failed",
				Detail:   backupStatus.Pipeline.Error,
			})
		}
	}

	writeJSON(w, http.StatusOK, domain.OverviewPayload{
		Alerts:       alertList,
		Devices:      devicesList,
		HubDeviceID:  hubID,
		MacAgent:     &macStatus,
		Standby:      &standbyInfo,
		Backup:       backupSummary,
		LocalHost:    snap.Host,
		LocalDocker:  localDocker,
		Remote:       remote,
		GitHub:       ghSummary,
		PrAutomation: prSummary,
		Ports:        portList,
		CollectedAt:  time.Now().UTC().Format(time.RFC3339Nano),
	})
}

func (s *Server) handleLocalHost(w http.ResponseWriter, r *http.Request) {
	s.refreshMacAgentIfRequested(r)
	writeJSON(w, http.StatusOK, s.hub.Snapshot().Host)
}

func (s *Server) handleLocalDocker(w http.ResponseWriter, r *http.Request) {
	status := s.refreshMacAgentIfRequested(r)
	snap := s.hub.Snapshot()
	if snap.Docker != nil {
		writeJSON(w, http.StatusOK, snap.Docker)
		return
	}
	writeJSON(w, http.StatusOK, offlineLocalDocker(status.LastSeenAt))
}

func (s *Server) handleRemoteNeolite(w http.ResponseWriter, r *http.Request) {
	refresh := forceRefresh(r)
	data, _ := cache.Get(s.store, "remote:neolite", 8*time.Second, refresh, func() (domain.RemoteServerInfo, error) {
		return host.CollectNeoliteLocal(r.Context(), s.remoteDocker, s.cfg.SSHHost, s.cfg.SSHPort), nil
	})
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) handleGitHub(w http.ResponseWriter, r *http.Request) {
	refresh := forceRefresh(r)
	data, _ := cache.Get(s.store, "github:summary", 45*time.Second, refresh, func() (domain.GitHubSummary, error) {
		return s.ghClient.Collect(r.Context()), nil
	})
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) handlePorts(w http.ResponseWriter, _ *http.Request) {
	snap := s.hub.Snapshot()
	portList := snap.Ports
	if len(portList) == 0 {
		portList = ports.BuildRegistry(offlineLocalDocker(snap.LastSeenAt))
	}
	collectedAt := time.Now().UTC().Format(time.RFC3339Nano)
	if snap.LastSeenAt != nil && *snap.LastSeenAt != "" {
		collectedAt = *snap.LastSeenAt
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ports":       portList,
		"collectedAt": collectedAt,
	})
}

func (s *Server) handleLocalDockerAction(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	action := domain.ContainerAction(r.PathValue("action"))
	if !docker.ContainerNameRe.MatchString(name) {
		writeErr(w, http.StatusBadRequest, "Invalid container name")
		return
	}
	if action != domain.ActionStart && action != domain.ActionStop && action != domain.ActionRestart {
		writeErr(w, http.StatusBadRequest, "Invalid action")
		return
	}
	if !s.hub.Status().Connected {
		writeErr(w, http.StatusServiceUnavailable, "MacBook agent is currently offline.")
		return
	}
	if _, err := s.hub.SendCommand(agenthub.CommandPayload{
		Kind:   "docker_action",
		Name:   name,
		Action: action,
	}, 25*time.Second); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"target": "local",
		"name":   name,
		"action": action,
	})
}

func (s *Server) handleLocalDockerLogs(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !docker.ContainerNameRe.MatchString(name) {
		writeErr(w, http.StatusBadRequest, "Invalid container name")
		return
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if tail == 0 {
		tail = 100
	}
	if !s.hub.Status().Connected {
		writeErr(w, http.StatusServiceUnavailable, "MacBook agent is currently offline.")
		return
	}
	raw, err := s.hub.SendCommand(agenthub.CommandPayload{
		Kind: "docker_logs",
		Name: name,
		Tail: tail,
	}, 25*time.Second)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var parsed struct {
		Logs string `json:"logs"`
	}
	_ = json.Unmarshal(raw, &parsed)
	writeJSON(w, http.StatusOK, map[string]any{
		"name":   name,
		"target": "local",
		"logs":   parsed.Logs,
	})
}

func (s *Server) handleRemoteDockerAction(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	action := domain.ContainerAction(r.PathValue("action"))
	if err := s.remoteDocker.Control(r.Context(), name, action); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.store.Invalidate("remote:neolite")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"target": "remote",
		"name":   name,
		"action": action,
	})
}

func (s *Server) handleRemoteDockerLogs(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	logs, err := s.remoteDocker.Logs(r.Context(), name, tail)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":   name,
		"target": "remote",
		"logs":   logs,
	})
}

func (s *Server) handleRemoteHostServiceLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	logs, err := host.GetNeoliteHostServiceLogs(r.Context(), id, tail)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":   id,
		"target": "host-service",
		"logs":   logs,
	})
}

func (s *Server) handlePrSummary(w http.ResponseWriter, r *http.Request) {
	if s.prClient == nil || !s.prClient.IsEnabled() {
		var pubURL string
		if s.prClient != nil {
			pubURL = s.prClient.GetConfig().PublicURL
		}
		writeJSON(w, http.StatusOK, domain.PrAutomationSummary{
			Enabled:     false,
			Reachable:   false,
			BaseURL:     pubURL,
			Status:      json.RawMessage("null"),
			Insights:    json.RawMessage("null"),
			Version:     json.RawMessage("null"),
			RecentLogs:  make([]domain.PrLogEntry, 0),
			CollectedAt: time.Now().UTC().Format(time.RFC3339Nano),
		})
		return
	}
	refresh := forceRefresh(r)
	data, _ := cache.Get(s.store, "pr:summary", 10*time.Second, refresh, func() (domain.PrAutomationSummary, error) {
		sum := s.prClient.CollectSummary(r.Context(), refresh)
		sum.Enabled = true
		return sum, nil
	})
	data.Enabled = true
	writeJSON(w, http.StatusOK, data)
}

const prAutomationRepoURL = "https://github.com/fzrilsh/pr-automation"

func (s *Server) handleIntegrationsPrGet(w http.ResponseWriter, _ *http.Request) {
	var cfg prbot.Config
	if s.prClient != nil {
		cfg = s.prClient.GetConfig()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":   cfg.Enabled,
		"baseUrl":   cfg.BaseURL,
		"publicUrl": cfg.PublicURL,
		"hasCookie": cfg.HasCookie,
		"repoUrl":   prAutomationRepoURL,
	})
}

func (s *Server) handleIntegrationsPrPut(w http.ResponseWriter, r *http.Request) {
	if s.prClient == nil {
		writeErr(w, http.StatusServiceUnavailable, "PR Bot client unavailable.")
		return
	}
	var body struct {
		Enabled   bool   `json:"enabled"`
		BaseURL   string `json:"baseUrl"`
		PublicURL string `json:"publicUrl"`
	}
	if err := readJSONBody(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	updated, err := s.prClient.UpdateConfig(prbot.Config{
		Enabled:   body.Enabled,
		BaseURL:   body.BaseURL,
		PublicURL: body.PublicURL,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.store != nil {
		s.store.Invalidate("pr:summary")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":   updated.Enabled,
		"baseUrl":   updated.BaseURL,
		"publicUrl": updated.PublicURL,
		"hasCookie": updated.HasCookie,
		"repoUrl":   prAutomationRepoURL,
	})
}

func (s *Server) handlePrLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if err := readJSONBody(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	if body.Password == "" {
		writeErr(w, http.StatusBadRequest, "Password is required.")
		return
	}
	if err := s.prClient.Login(r.Context(), body.Password); err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	s.store.Invalidate("pr:summary")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePrBotControl(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	var body struct {
		AccountID string `json:"accountId"`
	}
	_ = readJSONBody(w, r, &body)
	res, err := s.prClient.ControlBot(r.Context(), action, body.AccountID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.store.Invalidate("pr:summary")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(res)
}

func (s *Server) handlePrSurfControl(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	var body struct {
		AccountID string `json:"accountId"`
	}
	_ = readJSONBody(w, r, &body)
	res, err := s.prClient.ControlSurf(r.Context(), action, body.AccountID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.store.Invalidate("pr:summary")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(res)
}

func (s *Server) handlePrLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit == 0 {
		limit = 80
	}
	res, err := s.prClient.GetLogs(r.Context(), q.Get("level"), q.Get("q"), limit)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(res)
}

func (s *Server) handlePushConfig(w http.ResponseWriter, _ *http.Request) {
	pubKey, err := s.pushMgr.GetPublicKey()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"publicKey":         pubKey,
		"subscriptionCount": s.pushMgr.GetSubscriptionCount(),
	})
}

func (s *Server) handlePushSubscribe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Subscription   *push.SubscriptionInput `json:"subscription"`
		Endpoint       string                  `json:"endpoint"`
		ExpirationTime *int64                  `json:"expirationTime"`
		Keys           push.SubKeys            `json:"keys"`
	}
	if err := readJSONBody(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid subscription payload.")
		return
	}
	sub := push.SubscriptionInput{
		Endpoint:       body.Endpoint,
		ExpirationTime: body.ExpirationTime,
		Keys:           body.Keys,
	}
	if body.Subscription != nil {
		sub = *body.Subscription
	}
	count, err := s.pushMgr.AddSubscription(sub, r.Header.Get("User-Agent"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"subscriptionCount": count,
	})
}

func (s *Server) handlePushUnsubscribe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Endpoint string `json:"endpoint"`
	}
	if err := readJSONBody(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	if strings.TrimSpace(body.Endpoint) == "" {
		writeErr(w, http.StatusBadRequest, "Endpoint is required.")
		return
	}
	count, err := s.pushMgr.RemoveSubscription(body.Endpoint)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"subscriptionCount": count,
	})
}

func (s *Server) handlePushTest(w http.ResponseWriter, _ *http.Request) {
	res, err := s.pushMgr.SendToAll(push.Payload{
		Title: "OpsDeck Test Notification",
		Body:  "Push alerts are active for PR Bot, GitHub PRs/reviews, VPS neolite, and local Docker.",
		Tag:   "opsdeck-test",
		URL:   "/?tab=prbot",
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"sent":    res.Sent,
		"failed":  res.Failed,
		"removed": res.Removed,
		"errors":  res.Errors,
	})
}

// Keep unused context import checked
var _ = context.Background
