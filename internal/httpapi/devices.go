package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"opsdeck/internal/agenthub"
	"opsdeck/internal/cache"
	"opsdeck/internal/devices"
	"opsdeck/internal/docker"
	"opsdeck/internal/domain"
	"opsdeck/internal/host"
)

var validSystemdUnitRe = regexp.MustCompile(`^[a-zA-Z0-9@_.:-]{1,128}$`)

func (s *Server) hubDeviceID() string {
	if id := devices.SanitizeDeviceID(s.cfg.HubDeviceID); id != "" {
		return id
	}
	if id := devices.SanitizeDeviceID(s.cfg.ServerAlias); id != "" {
		return id
	}
	return "neolite"
}

func (s *Server) ensureDeviceStore() *devices.Store {
	s.devMu.Lock()
	defer s.devMu.Unlock()
	if s.devStore == nil {
		st := devices.NewStore(s.pgDB)
		label := strings.TrimSpace(s.cfg.HubDeviceLabel)
		if label == "" {
			label = s.hubDeviceID()
		}
		_ = st.EnsureSeedDevices(context.Background(), s.hubDeviceID(), label, strings.TrimSpace(s.cfg.AgentSecret) != "")
		s.devStore = st
	}
	return s.devStore
}

func (s *Server) getLocalHubRemote(ctx context.Context, refresh bool) domain.RemoteServerInfo {
	if s.store != nil {
		rem, _ := cache.Get(s.store, "remote:neolite", 8*time.Second, refresh, func() (domain.RemoteServerInfo, error) {
			return host.CollectNeoliteLocal(ctx, s.remoteDocker, s.cfg.SSHHost, s.cfg.SSHPort), nil
		})
		return rem
	}
	return host.CollectNeoliteLocal(ctx, s.remoteDocker, s.cfg.SSHHost, s.cfg.SSHPort)
}

func (s *Server) isLocalHubDevice(ctx context.Context, id string) bool {
	cleanID := devices.SanitizeDeviceID(id)
	if cleanID == "" {
		return false
	}
	if cleanID == s.hubDeviceID() || cleanID == "neolite" {
		if s.devStore != nil {
			if dev, err := s.devStore.GetDevice(ctx, cleanID); err == nil {
				return dev.Transport == devices.TransportLocal
			}
		}
		return cleanID == s.hubDeviceID()
	}
	if s.devStore != nil {
		if dev, err := s.devStore.GetDevice(ctx, cleanID); err == nil {
			return dev.Transport == devices.TransportLocal
		}
	}
	return false
}

func (s *Server) buildManagedDevices(ctx context.Context, remote *domain.RemoteServerInfo, refresh bool) []domain.ManagedDevice {
	signer, _ := s.sshSignerFromConfig()
	hubSSHAvail := signer != nil

	var remVal domain.RemoteServerInfo
	if remote != nil {
		remVal = *remote
	} else {
		remVal = s.getLocalHubRemote(ctx, refresh)
	}

	s.devMu.Lock()
	devStore := s.devStore
	s.devMu.Unlock()

	if devStore != nil {
		devs, err := devStore.ListDevices(ctx)
		if err == nil {
			out := make([]domain.ManagedDevice, 0, len(devs))
			seen := make(map[string]bool, len(devs))
			for _, d := range devs {
				seen[d.ID] = true
				var remPtr *domain.RemoteServerInfo
				if d.Transport == devices.TransportLocal {
					remPtr = &remVal
				}
				out = append(out, agenthub.BuildManagedDevice(d, s.hub, remPtr, hubSSHAvail))
			}
			if s.hub != nil {
				for _, cid := range s.hub.ConnectedDevices() {
					if !seen[cid] {
						out = append(out, agenthub.BuildManagedDevice(devices.Device{
							ID:        cid,
							Name:      cid,
							Kind:      devices.KindWorkstation,
							Transport: devices.TransportWS,
							Enabled:   true,
						}, s.hub, nil, false))
					}
				}
			}
			return out
		}
	}

	// Fallback when devStore is not attached (e.g. legacy tests).
	hubID := s.hubDeviceID()
	hubLabel := strings.TrimSpace(s.cfg.HubDeviceLabel)
	if hubLabel == "" {
		hubLabel = hubID
	}
	out := []domain.ManagedDevice{
		agenthub.BuildManagedDevice(devices.Device{
			ID:              hubID,
			Name:            hubLabel,
			Kind:            devices.KindServer,
			OS:              "linux",
			Transport:       devices.TransportLocal,
			AlertOffline:    true,
			DiskThresholdGB: devices.DefaultDiskThresholdGB,
			Enabled:         true,
			Capabilities:    []string{"telemetry", "docker", "hostServices", "ports"},
		}, s.hub, &remVal, hubSSHAvail),
	}
	seen := map[string]bool{hubID: true}
	if s.hub != nil {
		if s.hub.Status().Connected || s.hub.Snapshot().Host != nil {
			seen[agenthub.DefaultMacDeviceID] = true
			out = append(out, agenthub.BuildManagedDevice(devices.Device{
				ID:              agenthub.DefaultMacDeviceID,
				Name:            "MacBook Pro",
				Kind:            devices.KindWorkstation,
				OS:              "darwin",
				Transport:       devices.TransportWS,
				DiskThresholdGB: devices.DefaultDiskThresholdGB,
				Enabled:         true,
			}, s.hub, nil, false))
		}
		standbyInfo := s.hub.StandbyInfo(agenthub.DefaultStandbyDeviceID)
		if standbyInfo.Connected || standbyInfo.Snapshot != nil {
			seen[agenthub.DefaultStandbyDeviceID] = true
			out = append(out, agenthub.BuildManagedDevice(devices.Device{
				ID:              agenthub.DefaultStandbyDeviceID,
				Name:            "OPPO A58 Standby",
				Kind:            devices.KindStandby,
				OS:              "android",
				Arch:            "arm64",
				Transport:       devices.TransportWS,
				AlertOffline:    true,
				DiskThresholdGB: devices.DefaultDiskThresholdGB,
				Enabled:         true,
			}, s.hub, nil, false))
		}
		for _, cid := range s.hub.ConnectedDevices() {
			if !seen[cid] {
				out = append(out, agenthub.BuildManagedDevice(devices.Device{
					ID:        cid,
					Name:      cid,
					Kind:      devices.KindWorkstation,
					Transport: devices.TransportWS,
					Enabled:   true,
				}, s.hub, nil, false))
			}
		}
	}
	return out
}

func (s *Server) buildSingleManagedDevice(ctx context.Context, dev devices.Device) domain.ManagedDevice {
	signer, _ := s.sshSignerFromConfig()
	hubSSHAvail := signer != nil
	var remPtr *domain.RemoteServerInfo
	if dev.Transport == devices.TransportLocal {
		rem := s.getLocalHubRemote(ctx, false)
		remPtr = &rem
	}
	return agenthub.BuildManagedDevice(dev, s.hub, remPtr, hubSSHAvail)
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	list := s.buildManagedDevices(r.Context(), nil, forceRefresh(r))
	writeJSON(w, http.StatusOK, map[string]any{"devices": list})
}

func (s *Server) handleCreateDevice(w http.ResponseWriter, r *http.Request) {
	store := s.ensureDeviceStore()
	var body struct {
		ID              string   `json:"id"`
		Name            string   `json:"name"`
		Kind            string   `json:"kind"`
		OS              string   `json:"os"`
		Arch            string   `json:"arch"`
		AlertOffline    *bool    `json:"alertOffline"`
		DiskThresholdGB *float64 `json:"diskThresholdGb"`
		Tags            []string `json:"tags"`
	}
	if err := readJSONBody(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}

	devID := devices.SanitizeDeviceID(body.ID)
	if devID == "" {
		devID = devices.SanitizeDeviceID(body.Name)
	}
	if devID == "" {
		writeErr(w, http.StatusBadRequest, "Device id or name is required.")
		return
	}

	created, err := store.CreateDevice(r.Context(), devices.CreateDeviceInput{
		ID:              devID,
		Name:            body.Name,
		Kind:            body.Kind,
		OS:              body.OS,
		Arch:            body.Arch,
		Transport:       devices.TransportWS,
		AlertOffline:    body.AlertOffline,
		DiskThresholdGB: body.DiskThresholdGB,
		Tags:            body.Tags,
	})
	if err != nil {
		switch {
		case errors.Is(err, devices.ErrInvalidDeviceID), errors.Is(err, devices.ErrInvalidKind):
			writeErr(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, devices.ErrDeviceExists):
			writeErr(w, http.StatusConflict, err.Error())
		default:
			writeErr(w, http.StatusInternalServerError, err.Error())
		}
		return
	}

	enroll, err := store.CreateEnrollmentToken(r.Context(), created.ID, devices.DefaultEnrollmentTTL)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordEnrollmentToken(enroll)

	origin := s.requestBaseURL(r)
	writeJSON(w, http.StatusCreated, map[string]any{
		"device":          s.buildSingleManagedDevice(r.Context(), created),
		"enrollmentToken": enroll.Token,
		"expiresAt":       enroll.ExpiresAt,
		"install":         buildInstallSnippets(origin, enroll.Token),
	})
}

func (s *Server) handleGetDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	store := s.ensureDeviceStore()
	dev, err := store.GetDevice(r.Context(), id)
	if err != nil {
		if errors.Is(err, devices.ErrDeviceNotFound) {
			writeErr(w, http.StatusNotFound, "Device not found.")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.buildSingleManagedDevice(r.Context(), dev))
}

func (s *Server) handlePatchDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	store := s.ensureDeviceStore()

	var body struct {
		Name            *string   `json:"name"`
		Kind            *string   `json:"kind"`
		AlertOffline    *bool     `json:"alertOffline"`
		DiskThresholdGB *float64  `json:"diskThresholdGb"`
		Enabled         *bool     `json:"enabled"`
		Tags            *[]string `json:"tags"`
	}
	if err := readJSONBody(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}

	updated, err := store.UpdateDevice(r.Context(), id, devices.DevicePatch{
		Name:            body.Name,
		Kind:            body.Kind,
		AlertOffline:    body.AlertOffline,
		DiskThresholdGB: body.DiskThresholdGB,
		Enabled:         body.Enabled,
		Tags:            body.Tags,
	})
	if err != nil {
		switch {
		case errors.Is(err, devices.ErrDeviceNotFound):
			writeErr(w, http.StatusNotFound, "Device not found.")
		case errors.Is(err, devices.ErrInvalidKind):
			writeErr(w, http.StatusBadRequest, err.Error())
		default:
			writeErr(w, http.StatusInternalServerError, err.Error())
		}
		return
	}

	if body.Enabled != nil && !*body.Enabled && updated.Transport != devices.TransportLocal && s.hub != nil {
		s.hub.DisconnectDevice(updated.ID)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"device": s.buildSingleManagedDevice(r.Context(), updated),
	})
}

func (s *Server) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	store := s.ensureDeviceStore()
	err := store.DeleteDevice(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, devices.ErrCannotDeleteLocalHub):
			writeErr(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, devices.ErrDeviceNotFound):
			writeErr(w, http.StatusNotFound, "Device not found.")
		default:
			writeErr(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	if s.hub != nil {
		s.hub.DisconnectDevice(devices.SanitizeDeviceID(id))
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRotateDeviceToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	store := s.ensureDeviceStore()
	dev, err := store.GetDevice(r.Context(), id)
	if err != nil {
		if errors.Is(err, devices.ErrDeviceNotFound) {
			writeErr(w, http.StatusNotFound, "Device not found.")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if dev.Transport == devices.TransportLocal {
		writeErr(w, http.StatusBadRequest, "Local hub device does not use agent tokens.")
		return
	}

	rawToken, err := store.RotateToken(r.Context(), dev.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	enroll, err := store.CreateEnrollmentToken(r.Context(), dev.ID, devices.DefaultEnrollmentTTL)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordEnrollmentToken(enroll)

	if s.hub != nil {
		s.hub.DisconnectDevice(dev.ID)
	}
	refreshed, _ := store.GetDevice(r.Context(), dev.ID)
	origin := s.requestBaseURL(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"device":          s.buildSingleManagedDevice(r.Context(), refreshed),
		"token":           rawToken,
		"enrollmentToken": enroll.Token,
		"expiresAt":       enroll.ExpiresAt,
		"install":         buildInstallSnippets(origin, enroll.Token),
	})
}

func (s *Server) handleRevokeDeviceToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	store := s.ensureDeviceStore()
	dev, err := store.GetDevice(r.Context(), id)
	if err != nil {
		if errors.Is(err, devices.ErrDeviceNotFound) {
			writeErr(w, http.StatusNotFound, "Device not found.")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if dev.Transport == devices.TransportLocal {
		writeErr(w, http.StatusBadRequest, "Local hub device does not use agent tokens.")
		return
	}

	if err := store.RevokeToken(r.Context(), dev.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.hub != nil {
		s.hub.DisconnectDevice(dev.ID)
	}
	refreshed, _ := store.GetDevice(r.Context(), dev.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"device": s.buildSingleManagedDevice(r.Context(), refreshed),
	})
}

func (s *Server) handleDeviceDockerAction(w http.ResponseWriter, r *http.Request) {
	id := devices.SanitizeDeviceID(r.PathValue("id"))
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

	if s.isLocalHubDevice(r.Context(), id) {
		if s.remoteDocker == nil {
			writeErr(w, http.StatusServiceUnavailable, "Local Docker client unavailable.")
			return
		}
		if err := s.remoteDocker.Control(r.Context(), name, action); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if s.store != nil {
			s.store.Invalidate("remote:neolite")
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"target": id,
			"name":   name,
			"action": action,
		})
		return
	}

	if s.hub == nil || !s.hub.DeviceStatus(id).Connected {
		writeErr(w, http.StatusServiceUnavailable, fmt.Sprintf("Device %q is currently offline.", id))
		return
	}
	if _, err := s.hub.SendCommandToDevice(id, agenthub.CommandPayload{
		Kind:   "docker_action",
		Name:   name,
		Action: action,
	}, 25*time.Second); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"target": id,
		"name":   name,
		"action": action,
	})
}

func (s *Server) handleDeviceDockerLogs(w http.ResponseWriter, r *http.Request) {
	id := devices.SanitizeDeviceID(r.PathValue("id"))
	name := r.PathValue("name")
	if !docker.ContainerNameRe.MatchString(name) {
		writeErr(w, http.StatusBadRequest, "Invalid container name")
		return
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if tail == 0 {
		tail = 100
	}

	if s.isLocalHubDevice(r.Context(), id) {
		if s.remoteDocker == nil {
			writeErr(w, http.StatusServiceUnavailable, "Local Docker client unavailable.")
			return
		}
		logs, err := s.remoteDocker.Logs(r.Context(), name, tail)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"name":   name,
			"target": id,
			"logs":   logs,
		})
		return
	}

	if s.hub == nil || !s.hub.DeviceStatus(id).Connected {
		writeErr(w, http.StatusServiceUnavailable, fmt.Sprintf("Device %q is currently offline.", id))
		return
	}
	raw, err := s.hub.SendCommandToDevice(id, agenthub.CommandPayload{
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
		"target": id,
		"logs":   parsed.Logs,
	})
}

func (s *Server) handleDeviceServiceLogs(w http.ResponseWriter, r *http.Request) {
	id := devices.SanitizeDeviceID(r.PathValue("id"))
	serviceID := r.PathValue("serviceId")
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if tail <= 0 {
		tail = 100
	}
	if tail < 10 {
		tail = 10
	}
	if tail > 300 {
		tail = 300
	}

	if s.isLocalHubDevice(r.Context(), id) {
		logs, err := host.GetNeoliteHostServiceLogs(r.Context(), serviceID, tail)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"name":   serviceID,
			"target": id,
			"logs":   logs,
		})
		return
	}

	if !strings.HasPrefix(serviceID, "systemd:") {
		writeErr(w, http.StatusBadRequest, "Service logs are only available for hub host services and systemd services.")
		return
	}
	unit := strings.TrimPrefix(serviceID, "systemd:")
	if !validSystemdUnitRe.MatchString(unit) {
		writeErr(w, http.StatusBadRequest, "Invalid systemd unit name.")
		return
	}
	if s.hub == nil || !s.hub.DeviceStatus(id).Connected {
		writeErr(w, http.StatusServiceUnavailable, fmt.Sprintf("Device %q is currently offline.", id))
		return
	}
	logs, err := s.hub.RunCommandOnDevice(r.Context(), id, fmt.Sprintf("journalctl -u %s -n %d --no-pager", unit, tail))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":   serviceID,
		"target": id,
		"logs":   logs,
	})
}

func (s *Server) handleDeviceVNCStatus(w http.ResponseWriter, r *http.Request) {
	id := devices.SanitizeDeviceID(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "Invalid device ID.")
		return
	}
	s.writeDeviceVNCStatus(w, id)
}

func (s *Server) handleDeviceVNCWS(w http.ResponseWriter, r *http.Request) {
	id := devices.SanitizeDeviceID(r.PathValue("id"))
	if id == "" {
		http.Error(w, "Invalid device ID", http.StatusBadRequest)
		return
	}
	s.serveDeviceVNCWS(w, r, id)
}

func (s *Server) handleDeviceTerminalStatus(w http.ResponseWriter, r *http.Request) {
	id := devices.SanitizeDeviceID(r.PathValue("id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "Invalid device ID.")
		return
	}
	if s.isLocalHubDevice(r.Context(), id) {
		s.handleRemoteTerminalStatus(w, r)
		return
	}
	s.serveDevicePTYStatus(w, id)
}

func (s *Server) handleDeviceTerminalWS(w http.ResponseWriter, r *http.Request) {
	id := devices.SanitizeDeviceID(r.PathValue("id"))
	if id == "" {
		http.Error(w, "Invalid device ID", http.StatusBadRequest)
		return
	}
	if s.isLocalHubDevice(r.Context(), id) {
		s.handleRemoteTerminalWS(w, r)
		return
	}
	s.serveDevicePTYWS(w, r, id)
}
