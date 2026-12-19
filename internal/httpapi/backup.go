package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"opsdeck/internal/agenthub"
	"opsdeck/internal/auth"
	"opsdeck/internal/backup"
)

func (s *Server) pushBackupConfigToStandby() {
	if s.hub == nil || !s.hub.DeviceStatus(agenthub.DefaultStandbyDeviceID).Connected {
		return
	}
	go func() {
		_, _ = s.hub.SendCommandToDevice(
			agenthub.DefaultStandbyDeviceID,
			agenthub.CommandPayload{Kind: "sync_backup_config"},
			10*time.Second,
		)
	}()
}

func (s *Server) handleBackupStatus(w http.ResponseWriter, r *http.Request) {
	if s.backupMgr == nil {
		writeErr(w, http.StatusServiceUnavailable, "Backup manager is not initialized.")
		return
	}
	writeJSON(w, http.StatusOK, s.backupMgr.Status(r.Context()))
}

func (s *Server) handleBackupConfigUpdate(w http.ResponseWriter, r *http.Request) {
	if s.backupMgr == nil {
		writeErr(w, http.StatusServiceUnavailable, "Backup manager is not initialized.")
		return
	}
	var req backup.ConfigUpdateRequest
	if err := readJSONBody(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid backup configuration payload.")
		return
	}

	status, err := s.backupMgr.UpdateConfig(req)
	if err != nil {
		if errors.Is(err, backup.ErrInvalidConfig) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.pushBackupConfigToStandby()
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleBackupTest(w http.ResponseWriter, r *http.Request) {
	if s.backupMgr == nil {
		writeErr(w, http.StatusServiceUnavailable, "Backup manager is not initialized.")
		return
	}
	res, err := s.backupMgr.TestConnection(r.Context())
	if err != nil && (errors.Is(err, backup.ErrInvalidConfig) || errors.Is(err, backup.ErrRcloneNotConfigured)) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleBackupInit(w http.ResponseWriter, r *http.Request) {
	if s.backupMgr == nil {
		writeErr(w, http.StatusServiceUnavailable, "Backup manager is not initialized.")
		return
	}
	res, err := s.backupMgr.InitRepo(r.Context())
	if err != nil && (errors.Is(err, backup.ErrInvalidConfig) || errors.Is(err, backup.ErrRcloneNotConfigured)) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleBackupRun(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Runner string `json:"runner"`
	}
	if err := readJSONBody(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}

	runner := strings.ToLower(strings.TrimSpace(body.Runner))
	if runner == "" {
		runner = backup.RunnerAuto
	}

	switch runner {
	case backup.RunnerAuto, backup.RunnerBiznet:
		if s.backupMgr == nil {
			writeErr(w, http.StatusServiceUnavailable, "Backup manager is not initialized.")
			return
		}
		ps, err := s.backupMgr.TriggerBackup(r.Context())
		if err != nil {
			switch {
			case errors.Is(err, backup.ErrInvalidConfig), errors.Is(err, backup.ErrRcloneNotConfigured):
				writeErr(w, http.StatusBadRequest, err.Error())
			case errors.Is(err, backup.ErrBackupAlreadyRunning):
				writeErr(w, http.StatusConflict, err.Error())
			default:
				writeErr(w, http.StatusInternalServerError, err.Error())
			}
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"runner":   backup.RunnerBiznet,
			"pipeline": ps,
			"message":  ps.Message,
		})

	case backup.RunnerOppoA58:
		if s.hub == nil || !s.hub.DeviceStatus(agenthub.DefaultStandbyDeviceID).Connected {
			writeErr(w, http.StatusServiceUnavailable, "Standby agent \"oppo-a58\" is currently offline.")
			return
		}
		raw, err := s.hub.SendCommandToDevice(
			agenthub.DefaultStandbyDeviceID,
			agenthub.CommandPayload{Kind: "backup_now"},
			15*time.Second,
		)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		resp := map[string]any{
			"ok":      true,
			"runner":  backup.RunnerOppoA58,
			"message": "Offsite backup triggered on OPPO A58.",
		}
		var parsed json.RawMessage
		if len(raw) > 0 && json.Unmarshal(raw, &parsed) == nil {
			resp["result"] = parsed
		}
		writeJSON(w, http.StatusOK, resp)

	default:
		writeErr(w, http.StatusBadRequest, "Invalid runner: must be auto, biznet, or oppo-a58.")
	}
}

func (s *Server) handleBackupVerify(w http.ResponseWriter, r *http.Request) {
	if s.backupMgr == nil {
		writeErr(w, http.StatusServiceUnavailable, "Backup manager is not initialized.")
		return
	}
	res, err := s.backupMgr.VerifyIntegrity(r.Context())
	if err != nil && (errors.Is(err, backup.ErrInvalidConfig) || errors.Is(err, backup.ErrRcloneNotConfigured)) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleBackupPrune(w http.ResponseWriter, r *http.Request) {
	if s.backupMgr == nil {
		writeErr(w, http.StatusServiceUnavailable, "Backup manager is not initialized.")
		return
	}
	res, err := s.backupMgr.PruneNow(r.Context())
	if err != nil && (errors.Is(err, backup.ErrInvalidConfig) || errors.Is(err, backup.ErrRcloneNotConfigured)) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleBackupSnapshots(w http.ResponseWriter, r *http.Request) {
	if s.backupMgr == nil {
		writeErr(w, http.StatusServiceUnavailable, "Backup manager is not initialized.")
		return
	}
	q := r.URL.Query()
	limit := 20
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 1 {
			writeErr(w, http.StatusBadRequest, "Invalid limit parameter.")
			return
		}
		if n > 200 {
			n = 200
		}
		limit = n
	}

	runner := strings.ToLower(strings.TrimSpace(q.Get("runner")))
	switch runner {
	case "", "all", backup.RunnerBiznet, backup.RunnerOppoA58:
	default:
		writeErr(w, http.StatusBadRequest, "Invalid runner filter.")
		return
	}
	tag := strings.TrimSpace(q.Get("tag"))

	if !s.backupMgr.Store().HasRcloneConfig() {
		writeJSON(w, http.StatusOK, map[string]any{
			"snapshots":       []backup.SnapshotInfo{},
			"repoInitialized": false,
		})
		return
	}

	snaps, err := s.backupMgr.ListSnapshots(r.Context(), backup.SnapshotFilter{
		Limit:  limit,
		Runner: runner,
		Tag:    tag,
	})
	if err != nil {
		if errors.Is(err, backup.ErrRepoNotInitialized) {
			writeJSON(w, http.StatusOK, map[string]any{
				"snapshots":       []backup.SnapshotInfo{},
				"repoInitialized": false,
			})
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if snaps == nil {
		snaps = []backup.SnapshotInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"snapshots":       snaps,
		"repoInitialized": true,
	})
}

func (s *Server) handleBackupRecoveryKit(w http.ResponseWriter, r *http.Request) {
	if s.backupMgr == nil || s.authMgr == nil {
		writeErr(w, http.StatusServiceUnavailable, "Backup manager is not initialized.")
		return
	}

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
	kit, err := s.backupMgr.DownloadRecoveryKit(ip)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "Failed to generate recovery kit.")
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="opsdeck-recovery-kit.txt"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(kit))
}

func (s *Server) handleAgentBackupConfig(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil || !s.hub.VerifyAgentRequest(r) {
		writeErr(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	if s.backupMgr == nil {
		writeErr(w, http.StatusServiceUnavailable, "Backup manager unavailable")
		return
	}
	bundle, err := s.backupMgr.SyncBundle()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, bundle)
}
