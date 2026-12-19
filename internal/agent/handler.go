package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"opsdeck/internal/agenthub"
	"opsdeck/internal/config"
	"opsdeck/internal/devices"
	"opsdeck/internal/push"
)

type Handler struct {
	store        *Store
	pool         *ProviderPool
	memory       *MemoryManager
	flows        *FlowManager
	media        *MediaStore
	registry     *ToolRegistry
	orchestrator *Orchestrator
	hub          *agenthub.Hub
	devStore     *devices.Store
	cfg          config.ServerConfig
}

func NewSystem(deps BuiltinDeps, pushMgr *push.Manager) (*Handler, error) {
	var (
		store *Store
		err   error
	)
	if deps.PGDB != nil {
		store, err = NewStoreWithPostgres(deps.PGDB)
	} else {
		store, err = NewStore(deps.Config.DataDir)
	}
	if err != nil {
		return nil, err
	}
	SeedInitialKeysFromEnv(store)
	ClearStaleModelErrors(store)

	pool := NewProviderPool(store)
	memory := NewMemoryManager(store, pool)
	media := NewMediaStore(deps.Config.DataDir)
	deps.Store = store
	deps.Memory = memory
	deps.Media = media

	registry := NewToolRegistry()
	registry.SetMediaStore(media)
	RegisterBuiltinTools(registry, deps)

	orch := NewOrchestrator(store, pool, memory, registry, deps.Hub, pushMgr)
	orch.SetMediaStore(media)
	orch.SetDeviceStore(deps.Devices, deps.Config.HubDeviceID, deps.Config.HubDeviceLabel)

	if deps.Hub != nil {
		deps.Hub.SetHooks(agenthub.Hooks{
			OnRegister: func(reg agenthub.DeviceRegistration) {
				registry.SyncRemoteDevice(reg, deps.Hub)
			},
			OnDisconnect: func(deviceID string) {
				registry.ClearRemoteDevice(deviceID)
			},
			OnJobEvent: func(ev agenthub.JobEvent) {
				orch.HandleAsyncJobEvent(ev)
			},
		})
	}

	return &Handler{
		store:        store,
		pool:         pool,
		memory:       memory,
		flows:        orch.flows,
		media:        media,
		registry:     registry,
		orchestrator: orch,
		hub:          deps.Hub,
		devStore:     deps.Devices,
		cfg:          deps.Config,
	}, nil
}

func (h *Handler) Close() error {
	if h == nil || h.store == nil {
		return nil
	}
	return h.store.Close()
}

func (h *Handler) RegisterRoutes(mux *http.ServeMux, authWrap func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET /api/agent/status", authWrap(h.handleStatus))

	mux.Handle("GET /api/agent/sessions", authWrap(h.handleListSessions))
	mux.Handle("POST /api/agent/sessions", authWrap(h.handleCreateSession))
	mux.Handle("GET /api/agent/sessions/{id}", authWrap(h.handleGetSession))
	mux.Handle("PATCH /api/agent/sessions/{id}", authWrap(h.handlePatchSession))
	mux.Handle("DELETE /api/agent/sessions/{id}", authWrap(h.handleDeleteSession))
	mux.Handle("POST /api/agent/sessions/{id}/messages", authWrap(h.handleSendMessage))
	mux.Handle("POST /api/agent/sessions/{id}/cancel", authWrap(h.handleCancelSession))
	mux.Handle("GET /api/agent/sessions/{id}/events", authWrap(h.handleSessionEvents))
	mux.Handle("POST /api/agent/confirm/{approvalId}", authWrap(h.handleConfirm))
	mux.Handle("GET /api/agent/flows", authWrap(h.handleListFlows))
	mux.Handle("DELETE /api/agent/flows/{id}", authWrap(h.handleDeleteFlow))

	mux.Handle("GET /api/agent/keys", authWrap(h.handleListKeys))
	mux.Handle("POST /api/agent/keys", authWrap(h.handleCreateKey))
	mux.Handle("PATCH /api/agent/keys/{id}", authWrap(h.handlePatchKey))
	mux.Handle("DELETE /api/agent/keys/{id}", authWrap(h.handleDeleteKey))
	mux.Handle("POST /api/agent/keys/{id}/test", authWrap(h.handleTestKey))

	mux.Handle("GET /api/agent/settings", authWrap(h.handleGetSettings))
	mux.Handle("PUT /api/agent/settings", authWrap(h.handlePutSettings))

	mux.Handle("GET /api/agent/memory", authWrap(h.handleListMemory))
	mux.Handle("POST /api/agent/memory", authWrap(h.handleCreateMemory))
	mux.Handle("DELETE /api/agent/memory/{id}", authWrap(h.handleDeleteMemory))
	mux.Handle("GET /api/agent/tools", authWrap(h.handleListTools))
	mux.Handle("GET /api/agent/jobs", authWrap(h.handleListJobs))
	mux.Handle("POST /api/agent/uploads", authWrap(h.handleUploadFiles))
	mux.Handle("GET /api/agent/media/{id}", authWrap(h.handleGetMedia))
	mux.Handle("GET /ws/agent/voice", authWrap(h.handleVoiceWS))
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func readJSON(w http.ResponseWriter, r *http.Request, dest any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dest)
}

func writeSSEFrame(w http.ResponseWriter, flusher http.Flusher, ev StreamEvent) {
	b, err := json.Marshal(ev.Data)
	if err != nil {
		b = []byte("{}")
	}
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, string(b))
	if flusher != nil {
		flusher.Flush()
	}
}

func (h *Handler) handleStatus(w http.ResponseWriter, r *http.Request) {
	gReady, qReady := h.pool.ConfiguredProviders()
	keys, _ := h.store.ListProviderKeys()
	enabledKeys := 0
	for _, k := range keys {
		if k.Enabled {
			enabledKeys++
		}
	}
	var macStatus domainMacAgentStatusShim
	var ttsAvailable bool
	var ttsSampleRate int
	accTrusted := false
	scrTrusted := false
	if h.hub != nil {
		st := h.hub.Status()
		macStatus.Connected = st.Connected
		macStatus.LastSeenAt = st.LastSeenAt
		ttsAvailable, ttsSampleRate = h.hub.TTSStatus()
		if reg := h.hub.DeviceRegistration(); reg != nil {
			accTrusted = reg.AccessibilityTrusted
			scrTrusted = reg.ScreenRecordingTrusted
		}
	}
	tools := h.registry.ListSpecs()
	onlineDevices := h.buildOnlineDeviceSummaries(r.Context())

	writeJSON(w, http.StatusOK, map[string]any{
		"ready":                  gReady || qReady,
		"googleReady":            gReady,
		"groqReady":              qReady,
		"enabledKeyCount":        enabledKeys,
		"macConnected":           macStatus.Connected,
		"macLastSeenAt":          macStatus.LastSeenAt,
		"onlineDevices":          onlineDevices,
		"toolCount":              len(tools),
		"toolsCount":             len(tools),
		"ttsAvailable":           ttsAvailable,
		"ttsSampleRate":          ttsSampleRate,
		"accessibilityTrusted":   accTrusted,
		"screenRecordingTrusted": scrTrusted,
	})
}

type domainMacAgentStatusShim struct {
	Connected  bool
	LastSeenAt *string
}

func (h *Handler) buildOnlineDeviceSummaries(ctx context.Context) []map[string]any {
	out := make([]map[string]any, 0)
	seen := make(map[string]bool)

	if h.devStore != nil {
		if devs, err := h.devStore.ListDevices(ctx); err == nil {
			for _, d := range devs {
				online := d.Transport == devices.TransportLocal
				if !online && h.hub != nil {
					online = h.hub.DeviceStatus(d.ID).Connected
				}
				if !d.Enabled || !online {
					continue
				}
				seen[d.ID] = true
				md := agenthub.BuildManagedDevice(d, h.hub, nil, true)
				if d.Transport == devices.TransportLocal {
					md.Online = true
					if !containsCapString(md.Capabilities, "shell") {
						md.Capabilities = append(md.Capabilities, "shell")
					}
				}
				out = append(out, map[string]any{
					"id":                   md.ID,
					"name":                 md.Name,
					"os":                   md.OS,
					"kind":                 md.Kind,
					"online":               true,
					"capabilities":         md.Capabilities,
					"accessibilityTrusted": md.AccessibilityTrusted,
				})
			}
		}
	}

	if len(out) == 0 {
		hubID := devices.SanitizeDeviceID(h.cfg.HubDeviceID)
		if hubID == "" {
			hubID = "neolite"
		}
		hubLabel := strings.TrimSpace(h.cfg.HubDeviceLabel)
		if hubLabel == "" {
			hubLabel = hubID
		}
		seen[hubID] = true
		out = append(out, map[string]any{
			"id":                   hubID,
			"name":                 hubLabel,
			"os":                   "linux",
			"kind":                 devices.KindServer,
			"online":               true,
			"capabilities":         []string{"telemetry", "docker", "hostServices", "ports", "shell"},
			"accessibilityTrusted": false,
		})
	}

	if h.hub != nil {
		for _, id := range h.hub.ListOnlineDevices() {
			if seen[id] {
				continue
			}
			md := agenthub.BuildManagedDevice(devices.Device{
				ID:        id,
				Name:      id,
				Kind:      devices.KindWorkstation,
				Transport: devices.TransportWS,
				Enabled:   true,
			}, h.hub, nil, false)
			if reg := h.hub.GetDeviceRegistration(id); reg != nil && reg.Label != "" {
				md.Name = reg.Label
			}
			out = append(out, map[string]any{
				"id":                   md.ID,
				"name":                 md.Name,
				"os":                   md.OS,
				"kind":                 md.Kind,
				"online":               true,
				"capabilities":         md.Capabilities,
				"accessibilityTrusted": md.AccessibilityTrusted,
			})
		}
	}
	return out
}

func containsCapString(caps []string, want string) bool {
	for _, c := range caps {
		if strings.EqualFold(strings.TrimSpace(c), want) {
			return true
		}
	}
	return false
}

func (h *Handler) handleListSessions(w http.ResponseWriter, _ *http.Request) {
	sessions, err := h.store.ListSessions(50)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

func (h *Handler) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Title string `json:"title"`
		Mode  string `json:"mode"`
		Tier  string `json:"tier"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	sess, err := h.store.CreateSession(body.Title, body.Mode, body.Tier)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"session": sess})
}

func (h *Handler) handleGetSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sess, err := h.store.GetSession(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Session not found.")
		return
	}
	msgs, err := h.store.ListMessages(id, 200)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	jobs, _ := h.store.ListAsyncJobs(id, 20)
	pending := h.registry.ListPendingApprovals(id)
	writeJSON(w, http.StatusOK, map[string]any{
		"session":          sess,
		"messages":         msgs,
		"jobs":             jobs,
		"pendingApprovals": pending,
	})
}

func (h *Handler) handlePatchSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Title string `json:"title"`
		Tier  string `json:"tier"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	if err := h.store.UpdateSession(id, body.Title, body.Tier); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sess, err := h.store.GetSession(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Session not found.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": sess})
}

func (h *Handler) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.store.DeleteSession(id); err != nil {
		writeErr(w, http.StatusNotFound, "Session not found.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handleSendMessage(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	var body struct {
		Content        string        `json:"content"`
		Tier           string        `json:"tier"`
		AttachmentIDs  []string      `json:"attachmentIds"`
		DesktopMode    string        `json:"desktopMode"`
		ActiveDeviceID string        `json:"activeDeviceId"`
		Mentions       []ChatMention `json:"mentions"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}

	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}

	doneCh := make(chan struct{})
	events := make(chan StreamEvent, 32)
	go func() {
		defer close(doneCh)
		_, _ = h.orchestrator.RunChatTurnWithMentions(r.Context(), sessionID, body.Content, body.Tier, body.AttachmentIDs, body.DesktopMode, body.ActiveDeviceID, body.Mentions, func(ev StreamEvent) {
			events <- ev
		})
		close(events)
	}()

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case ev, ok := <-events:
			if !ok {
				<-doneCh
				return
			}
			writeSSEFrame(w, flusher, ev)
		case <-keepalive.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		case <-r.Context().Done():
			return
		}
	}
}

func (h *Handler) handleSessionEvents(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, ": connected\n\n")
	if flusher != nil {
		flusher.Flush()
	}

	ch, unsub := h.orchestrator.Subscribe(sessionID)
	defer unsub()

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return
			}
			writeSSEFrame(w, flusher, ev)
		case <-keepalive.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		case <-r.Context().Done():
			return
		}
	}
}

func (h *Handler) handleConfirm(w http.ResponseWriter, r *http.Request) {
	approvalID := r.PathValue("approvalId")
	var body struct {
		Decision     string          `json:"decision"`
		Approved     *bool           `json:"approved"`
		OverrideArgs json.RawMessage `json:"overrideArgs"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	approved := false
	if body.Approved != nil {
		approved = *body.Approved
	} else {
		dec := strings.ToLower(strings.TrimSpace(body.Decision))
		approved = dec == "approve" || dec == "approved" || dec == "yes"
	}
	if err := h.registry.ResolveConfirmation(approvalID, approved, body.OverrideArgs); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "approved": approved})
}

func (h *Handler) handleCancelSession(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	cancelled := h.orchestrator.CancelSession(sessionID)
	writeJSON(w, http.StatusOK, map[string]bool{
		"ok":        true,
		"cancelled": cancelled,
	})
}

func (h *Handler) handleListFlows(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	osFilter := strings.TrimSpace(r.URL.Query().Get("os"))
	filterByOS := func(items []DesktopFlow) []DesktopFlow {
		if osFilter == "" {
			return items
		}
		out := make([]DesktopFlow, 0, len(items))
		for _, f := range items {
			if strings.EqualFold(f.OS, osFilter) {
				out = append(out, f)
			}
		}
		return out
	}
	if q != "" && h.flows != nil {
		hits, err := h.flows.Search(r.Context(), q, 20)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"flows": filterByOS(hits)})
		return
	}
	flows, err := h.store.ListDesktopFlows(100)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"flows": filterByOS(flows)})
}

func (h *Handler) handleDeleteFlow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.store.DeleteDesktopFlow(id); err != nil {
		writeErr(w, http.StatusNotFound, "Flow not found.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handleListKeys(w http.ResponseWriter, _ *http.Request) {
	keys, err := h.store.ListProviderKeys()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

func (h *Handler) handleCreateKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider string `json:"provider"`
		Label    string `json:"label"`
		APIKey   string `json:"apiKey"`
		Priority int    `json:"priority"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	created, err := h.store.CreateProviderKey(body.Provider, body.Label, body.APIKey, body.Priority)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"key": created})
}

func (h *Handler) handlePatchKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Enabled *bool   `json:"enabled"`
		Label   *string `json:"label"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	if err := h.store.UpdateProviderKey(id, body.Enabled, body.Label); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.pool.ClearKeyCooldowns(id)
	keys, _ := h.store.ListProviderKeys()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "keys": keys})
}

func (h *Handler) handleDeleteKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.store.DeleteProviderKey(id); err != nil {
		writeErr(w, http.StatusNotFound, "Key not found.")
		return
	}
	h.pool.ClearKeyCooldowns(id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handleTestKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sec, err := h.store.GetKeySecretByID(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "Key not found.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	msg, testErr := h.pool.TestKey(ctx, sec.Provider, sec.APIKey)
	if testErr != nil {
		h.store.MarkProviderKeyStatus(id, truncateText(testErr.Error(), 240), "")
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": testErr.Error()})
		return
	}
	h.pool.ClearKeyCooldowns(id)
	h.store.MarkProviderKeyStatus(id, "", "")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

func (h *Handler) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	snap := LoadConfigSnapshot(h.store)
	writeJSON(w, http.StatusOK, snap)
}

func (h *Handler) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var body AgentConfigSnapshot
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	saved, err := SaveConfigSnapshot(h.store, body)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (h *Handler) handleListMemory(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q != "" {
		hits, err := h.memory.Search(r.Context(), q, 10)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"memories": hits})
		return
	}
	items, err := h.store.ListMemories(100)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"memories": items})
}

func (h *Handler) handleCreateMemory(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Category string `json:"category"`
		Title    string `json:"title"`
		Content  string `json:"content"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	rec, err := h.memory.Save(r.Context(), body.Category, body.Title, body.Content, "manual")
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"memory": rec})
}

func (h *Handler) handleDeleteMemory(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid memory ID.")
		return
	}
	if err := h.store.DeleteMemory(id); err != nil {
		writeErr(w, http.StatusNotFound, "Memory not found.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Handler) handleListTools(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"tools": h.registry.ListSpecs()})
}

func (h *Handler) handleListJobs(w http.ResponseWriter, r *http.Request) {
	sessionID := r.URL.Query().Get("sessionId")
	jobs, err := h.store.ListAsyncJobs(sessionID, 30)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

func isSafeInlineMediaType(rawMime string) bool {
	base := baseMimeType(rawMime)
	switch base {
	case "image/jpeg", "image/png", "image/webp", "image/gif", "application/pdf", "text/plain":
		return true
	default:
		return strings.HasPrefix(base, "audio/")
	}
}

func (h *Handler) handleUploadFiles(w http.ResponseWriter, r *http.Request) {
	if h.media == nil {
		writeErr(w, http.StatusServiceUnavailable, "Media store unavailable.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 22<<20)
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "too large") {
			writeErr(w, http.StatusRequestEntityTooLarge, "Upload exceeds 22 MiB total request limit.")
			return
		}
		writeErr(w, http.StatusBadRequest, "Invalid multipart upload: "+err.Error())
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	headers := append([]*multipart.FileHeader(nil), r.MultipartForm.File["files"]...)
	headers = append(headers, r.MultipartForm.File["file"]...)
	if len(headers) == 0 {
		writeErr(w, http.StatusBadRequest, "No files attached.")
		return
	}
	if len(headers) > maxAttachmentsPerMsg {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("At most %d files can be uploaded per message.", maxAttachmentsPerMsg))
		return
	}

	saved := make([]MediaAttachment, 0, len(headers))
	for _, fh := range headers {
		f, err := fh.Open()
		if err != nil {
			writeErr(w, http.StatusBadRequest, "Unable to read uploaded file.")
			return
		}
		data, rerr := io.ReadAll(io.LimitReader(f, maxUploadBytes+1))
		_ = f.Close()
		if rerr != nil {
			writeErr(w, http.StatusBadRequest, "Failed while reading uploaded file.")
			return
		}
		if len(data) > maxUploadBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("File %q exceeds %d MiB limit.", fh.Filename, maxUploadBytes>>20))
			return
		}
		att, serr := h.media.SaveUploadedFile(fh.Filename, fh.Header.Get("Content-Type"), data)
		if serr != nil {
			writeErr(w, http.StatusBadRequest, serr.Error())
			return
		}
		saved = append(saved, *att)
	}
	writeJSON(w, http.StatusCreated, map[string]any{"attachments": saved})
}

func (h *Handler) handleGetMedia(w http.ResponseWriter, r *http.Request) {
	if h.media == nil {
		writeErr(w, http.StatusNotFound, "Media store unavailable.")
		return
	}
	id := r.PathValue("id")
	data, att, err := h.media.ReadWithMeta(id)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeErr(w, http.StatusNotFound, "Attachment not found.")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	safeName := sanitizeUploadFilename(att.Filename)
	dispType := "attachment"
	if isSafeInlineMediaType(att.MimeType) {
		dispType = "inline"
	} else {
		w.Header().Set("Content-Security-Policy", "sandbox")
	}
	if disp := mime.FormatMediaType(dispType, map[string]string{"filename": safeName}); disp != "" {
		w.Header().Set("Content-Disposition", disp)
	}
	w.Header().Set("Content-Type", att.MimeType)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
