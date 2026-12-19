package agenthub

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"opsdeck/internal/devices"
	"opsdeck/internal/domain"
)

const (
	DefaultMacDeviceID     = "macbook"
	DefaultStandbyDeviceID = "oppo-a58"
	FrameFlagVNCData       = uint16(0x0010)
	FrameFlagPTYData       = uint16(0x0020)
)

type Snapshot struct {
	Host         *domain.LocalHostInfo    `json:"host"`
	Docker       *domain.DockerInventory  `json:"docker"`
	Ports        []domain.PortEntry       `json:"ports"`
	HostServices []domain.HostServiceInfo `json:"hostServices,omitempty"`
	LastSeenAt   *string                  `json:"lastSeenAt"`
}

type CommandPayload struct {
	Kind   string                 `json:"kind"`
	Name   string                 `json:"name,omitempty"`
	Action domain.ContainerAction `json:"action,omitempty"`
	Tail   int                    `json:"tail,omitempty"`
	Args   json.RawMessage        `json:"args,omitempty"`
}

type RemoteToolSpec struct {
	Name                 string          `json:"name"`
	Description          string          `json:"description"`
	RequiresConfirmation bool            `json:"requiresConfirmation"`
	ParametersSchema     json.RawMessage `json:"parametersSchema"`
}

type DeviceRegistration struct {
	DeviceID               string           `json:"deviceId"`
	Label                  string           `json:"label"`
	OS                     string           `json:"os,omitempty"`
	Arch                   string           `json:"arch,omitempty"`
	Kind                   string           `json:"kind,omitempty"`
	Capabilities           []string         `json:"capabilities,omitempty"`
	Username               string           `json:"username,omitempty"`
	HomeDir                string           `json:"homeDir,omitempty"`
	TTSAvailable           bool             `json:"ttsAvailable"`
	TTSSampleRate          int              `json:"ttsSampleRate"`
	VNCAvailable           bool             `json:"vncAvailable"`
	AccessibilityTrusted   bool             `json:"accessibilityTrusted"`
	ScreenRecordingTrusted bool             `json:"screenRecordingTrusted"`
	Tools                  []RemoteToolSpec `json:"tools"`
}

type JobEvent struct {
	JobID          string `json:"jobId"`
	SessionID      string `json:"sessionId"`
	DeviceID       string `json:"deviceId"`
	Status         string `json:"status"`
	Title          string `json:"title,omitempty"`
	ConversationID string `json:"conversationId,omitempty"`
	Summary        string `json:"summary,omitempty"`
	Output         string `json:"output,omitempty"`
	Error          string `json:"error,omitempty"`
	Timestamp      string `json:"timestamp,omitempty"`
}

type Hooks struct {
	OnRegister   func(DeviceRegistration)
	OnDisconnect func(deviceID string)
	OnJobEvent   func(JobEvent)
}

type TTSChunkEvent struct {
	StreamID string
	Flags    uint16
	PCM      []byte
	Done     bool
	Err      string
}

type VNCEvent struct {
	StreamID string
	Data     []byte
	Ready    bool
	Closed   bool
	Err      string
}

type PTYEvent struct {
	StreamID string
	Data     []byte
	Ready    bool
	Shell    string
	Cols     int
	Rows     int
	Closed   bool
	Reason   string
	Err      string
}

type pendingRPC struct {
	ch chan rpcResult
}

type rpcResult struct {
	data    json.RawMessage
	content string
	err     error
}

type vncSubEntry struct {
	deviceID string
	ch       chan VNCEvent
}

type ptySubEntry struct {
	deviceID string
	ch       chan PTYEvent
}

type deviceSlot struct {
	deviceID        string
	conn            *websocket.Conn
	writeMu         sync.Mutex
	reg             *DeviceRegistration
	lastSeenAt      *string
	lastTouchAt     time.Time
	macSnapshot     Snapshot
	standbySnapshot *domain.StandbyDeviceSnapshot
	pending         map[string]*pendingRPC
}

func newDeviceSlot(deviceID string) *deviceSlot {
	return &deviceSlot{
		deviceID: deviceID,
		macSnapshot: Snapshot{
			Ports: make([]domain.PortEntry, 0),
		},
		pending: make(map[string]*pendingRPC),
	}
}

type Hub struct {
	agentSecret string
	devStore    *devices.Store
	upgrader    websocket.Upgrader

	mu      sync.RWMutex
	devices map[string]*deviceSlot
	ttsSubs map[string]chan TTSChunkEvent
	vncSubs map[string]vncSubEntry
	ptySubs map[string]*ptySubEntry
	hooks   Hooks
}

func NewHub(agentSecret string) *Hub {
	return &Hub{
		agentSecret: strings.TrimSpace(agentSecret),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  65536,
			WriteBufferSize: 65536,
			CheckOrigin:     func(_ *http.Request) bool { return true },
		},
		devices: make(map[string]*deviceSlot),
		ttsSubs: make(map[string]chan TTSChunkEvent),
		vncSubs: make(map[string]vncSubEntry),
		ptySubs: make(map[string]*ptySubEntry),
	}
}

func (h *Hub) SetDeviceStore(store *devices.Store) {
	h.mu.Lock()
	h.devStore = store
	h.mu.Unlock()
}

func (h *Hub) DeviceStore() *devices.Store {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.devStore
}

func extractBearerToken(authHeader string) string {
	if !strings.HasPrefix(authHeader, "Bearer ") {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
}

func (h *Hub) verifySecret(authHeader string) bool {
	if h.agentSecret == "" {
		return false
	}
	provided := extractBearerToken(authHeader)
	if provided == "" || len(provided) != len(h.agentSecret) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(h.agentSecret)) == 1
}

// VerifyAgentRequest authenticates HTTP pull requests from managed agents using per-device tokens or shared legacy Bearer secret.
func (h *Hub) VerifyAgentRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	devStore := h.DeviceStore()
	if devStore != nil {
		devID := strings.TrimSpace(r.URL.Query().Get("deviceId"))
		if devID == "" {
			devID = strings.TrimSpace(r.Header.Get("X-OpsDeck-Device-ID"))
		}
		if devID != "" {
			token := extractBearerToken(r.Header.Get("Authorization"))
			_, err := devStore.AuthenticateDevice(r.Context(), devID, token, h.agentSecret)
			return err == nil
		}
	}
	return h.verifySecret(r.Header.Get("Authorization"))
}

func normalizeDeviceID(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" {
		return DefaultMacDeviceID
	}
	return id
}

func (h *Hub) getOrCreateSlotLocked(deviceID string) *deviceSlot {
	deviceID = normalizeDeviceID(deviceID)
	slot, ok := h.devices[deviceID]
	if !ok {
		slot = newDeviceSlot(deviceID)
		h.devices[deviceID] = slot
	}
	return slot
}

func deviceOfflineError(deviceID string) error {
	if deviceID == "" || deviceID == DefaultMacDeviceID {
		return errors.New("MacBook agent is currently offline.")
	}
	return fmt.Errorf("Device agent %q is currently offline.", deviceID)
}

func (h *Hub) DeviceStatus(deviceID string) domain.MacAgentStatus {
	deviceID = normalizeDeviceID(deviceID)
	h.mu.RLock()
	defer h.mu.RUnlock()
	slot := h.devices[deviceID]
	if slot == nil {
		return domain.MacAgentStatus{}
	}
	var lastSeenCopy *string
	if slot.lastSeenAt != nil {
		v := *slot.lastSeenAt
		lastSeenCopy = &v
	}
	return domain.MacAgentStatus{
		Connected:  slot.conn != nil,
		LastSeenAt: lastSeenCopy,
	}
}

func (h *Hub) ConnectedDevices() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]string, 0, len(h.devices))
	for id, slot := range h.devices {
		if slot != nil && slot.conn != nil {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func (h *Hub) ListOnlineDevices() []string {
	return h.ConnectedDevices()
}

func (h *Hub) Status() domain.MacAgentStatus {
	return h.DeviceStatus(DefaultMacDeviceID)
}

func (h *Hub) GetDeviceSnapshot(deviceID string) Snapshot {
	deviceID = normalizeDeviceID(deviceID)
	h.mu.RLock()
	defer h.mu.RUnlock()
	slot := h.devices[deviceID]
	if slot == nil {
		return Snapshot{Ports: make([]domain.PortEntry, 0)}
	}
	snap := slot.macSnapshot
	if snap.Ports == nil {
		snap.Ports = make([]domain.PortEntry, 0)
	} else {
		snap.Ports = append([]domain.PortEntry(nil), snap.Ports...)
	}
	if snap.HostServices != nil {
		snap.HostServices = append([]domain.HostServiceInfo(nil), snap.HostServices...)
	}
	if snap.LastSeenAt == nil && slot.lastSeenAt != nil {
		v := *slot.lastSeenAt
		snap.LastSeenAt = &v
	}
	return snap
}

func (h *Hub) Snapshot() Snapshot {
	return h.GetDeviceSnapshot(DefaultMacDeviceID)
}

func (h *Hub) StandbyInfo(deviceID string) domain.StandbyDeviceInfo {
	deviceID = normalizeDeviceID(deviceID)
	if strings.TrimSpace(deviceID) == "" || deviceID == DefaultMacDeviceID {
		deviceID = DefaultStandbyDeviceID
	}
	h.mu.RLock()
	defer h.mu.RUnlock()

	label := "OPPO A58 Standby"
	if deviceID != DefaultStandbyDeviceID {
		label = deviceID
	}
	slot := h.devices[deviceID]
	if slot == nil {
		return domain.StandbyDeviceInfo{
			DeviceID:  deviceID,
			Label:     label,
			Connected: false,
		}
	}

	if slot.reg != nil && slot.reg.Label != "" {
		label = slot.reg.Label
	}
	var lastSeenCopy *string
	if slot.lastSeenAt != nil {
		v := *slot.lastSeenAt
		lastSeenCopy = &v
	}

	var snapCopy *domain.StandbyDeviceSnapshot
	if slot.standbySnapshot != nil {
		cp := *slot.standbySnapshot
		if cp.Label != "" {
			label = cp.Label
		}
		if slot.standbySnapshot.Services != nil {
			cp.Services = append([]domain.StandbyServiceStatus(nil), slot.standbySnapshot.Services...)
		}
		if slot.standbySnapshot.HealthChecks != nil {
			cp.HealthChecks = append([]domain.StandbyHealthCheck(nil), slot.standbySnapshot.HealthChecks...)
		}
		if slot.standbySnapshot.Storage != nil {
			d := *slot.standbySnapshot.Storage
			cp.Storage = &d
		}
		if slot.standbySnapshot.Sync.Targets != nil {
			cp.Sync.Targets = append([]domain.StandbySyncTargetResult(nil), slot.standbySnapshot.Sync.Targets...)
		}
		if slot.standbySnapshot.Sync.PGDatabases != nil {
			cp.Sync.PGDatabases = append([]string(nil), slot.standbySnapshot.Sync.PGDatabases...)
		}
		snapCopy = &cp
	}

	return domain.StandbyDeviceInfo{
		DeviceID:   deviceID,
		Label:      label,
		Connected:  slot.conn != nil,
		LastSeenAt: lastSeenCopy,
		Snapshot:   snapCopy,
	}
}

func (h *Hub) GetDeviceRegistration(deviceID string) *DeviceRegistration {
	deviceID = normalizeDeviceID(deviceID)
	h.mu.RLock()
	defer h.mu.RUnlock()
	slot := h.devices[deviceID]
	if slot == nil || slot.conn == nil || slot.reg == nil {
		return nil
	}
	cp := *slot.reg
	if slot.reg.Capabilities != nil {
		cp.Capabilities = append([]string(nil), slot.reg.Capabilities...)
	}
	if slot.reg.Tools != nil {
		cp.Tools = append([]RemoteToolSpec(nil), slot.reg.Tools...)
	}
	return &cp
}

func (h *Hub) DeviceRegistration() *DeviceRegistration {
	return h.GetDeviceRegistration(DefaultMacDeviceID)
}

func randomReqID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (h *Hub) SetHooks(hooks Hooks) {
	h.mu.Lock()
	h.hooks = hooks
	regs := make([]DeviceRegistration, 0, len(h.devices))
	for _, slot := range h.devices {
		if slot != nil && slot.conn != nil && slot.reg != nil {
			regs = append(regs, *slot.reg)
		}
	}
	h.mu.Unlock()
	if hooks.OnRegister != nil {
		for _, reg := range regs {
			hooks.OnRegister(reg)
		}
	}
}

func (h *Hub) ListDeviceTools() map[string][]RemoteToolSpec {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string][]RemoteToolSpec)
	for id, slot := range h.devices {
		if slot == nil || slot.conn == nil || slot.reg == nil {
			continue
		}
		devID := slot.reg.DeviceID
		if devID == "" {
			devID = id
		}
		copied := make([]RemoteToolSpec, len(slot.reg.Tools))
		copy(copied, slot.reg.Tools)
		out[devID] = copied
	}
	return out
}

func (h *Hub) sendRPCToDeviceCtx(ctx context.Context, deviceID string, msg map[string]any, timeout time.Duration) (rpcResult, error) {
	deviceID = normalizeDeviceID(deviceID)
	h.mu.Lock()
	slot := h.devices[deviceID]
	if slot == nil || slot.conn == nil {
		h.mu.Unlock()
		return rpcResult{}, deviceOfflineError(deviceID)
	}
	conn := slot.conn
	reqID := randomReqID()
	msg["reqId"] = reqID
	resCh := make(chan rpcResult, 1)
	slot.pending[reqID] = &pendingRPC{ch: resCh}
	h.mu.Unlock()

	slot.writeMu.Lock()
	_ = conn.SetWriteDeadline(time.Now().Add(25 * time.Second))
	writeErr := conn.WriteJSON(msg)
	slot.writeMu.Unlock()
	if writeErr != nil {
		h.mu.Lock()
		delete(slot.pending, reqID)
		h.mu.Unlock()
		return rpcResult{}, writeErr
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case res := <-resCh:
		return res, res.err
	case <-ctx.Done():
		h.mu.Lock()
		delete(slot.pending, reqID)
		h.mu.Unlock()
		return rpcResult{}, ctx.Err()
	case <-timer.C:
		h.mu.Lock()
		delete(slot.pending, reqID)
		h.mu.Unlock()
		return rpcResult{}, fmt.Errorf("Device agent %q command timed out.", deviceID)
	}
}

func (h *Hub) sendRPCToDevice(deviceID string, msg map[string]any, timeout time.Duration) (rpcResult, error) {
	return h.sendRPCToDeviceCtx(context.Background(), deviceID, msg, timeout)
}

func (h *Hub) SendCommandToDevice(deviceID string, payload CommandPayload, timeout time.Duration) (json.RawMessage, error) {
	msg := map[string]any{
		"type": "cmd",
		"kind": payload.Kind,
	}
	if payload.Name != "" {
		msg["name"] = payload.Name
	}
	if payload.Action != "" {
		msg["action"] = payload.Action
	}
	if payload.Tail > 0 {
		msg["tail"] = payload.Tail
	}
	if len(payload.Args) > 0 {
		msg["args"] = payload.Args
	}
	res, err := h.sendRPCToDevice(deviceID, msg, timeout)
	return res.data, err
}

func (h *Hub) SendCommand(payload CommandPayload, timeout time.Duration) (json.RawMessage, error) {
	return h.SendCommandToDevice(DefaultMacDeviceID, payload, timeout)
}

func (h *Hub) CallTool(deviceID, toolName string, args json.RawMessage, timeout time.Duration) (string, error) {
	return h.callToolCtx(context.Background(), deviceID, toolName, args, timeout)
}

func (h *Hub) callToolCtx(ctx context.Context, deviceID, toolName string, args json.RawMessage, timeout time.Duration) (string, error) {
	targetID := normalizeDeviceID(deviceID)
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if timeout <= 0 {
		timeout = 65 * time.Second
	}
	res, err := h.sendRPCToDeviceCtx(ctx, targetID, map[string]any{
		"type":     "tool_call",
		"toolName": toolName,
		"args":     args,
	}, timeout)
	if err != nil {
		return "", err
	}
	if res.content != "" {
		return res.content, nil
	}
	if len(res.data) > 0 {
		return string(res.data), nil
	}
	return "OK", nil
}

func (h *Hub) CallToolOnDevice(ctx context.Context, deviceID, name string, args json.RawMessage) (string, error) {
	timeout := 65 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 && rem < timeout {
			timeout = rem
		}
	}
	return h.callToolCtx(ctx, deviceID, name, args, timeout)
}

func (h *Hub) RunCommandOnDevice(ctx context.Context, deviceID, cmd string) (string, error) {
	toolName := "run_shell"
	if reg := h.GetDeviceRegistration(deviceID); reg != nil {
		hasRunShell := false
		hasMacShell := false
		for _, t := range reg.Tools {
			switch t.Name {
			case "run_shell":
				hasRunShell = true
			case "mac_run_shell":
				hasMacShell = true
			}
		}
		if !hasRunShell && hasMacShell {
			toolName = "mac_run_shell"
		}
	}
	payload, err := json.Marshal(map[string]string{"command": cmd})
	if err != nil {
		return "", err
	}
	return h.CallToolOnDevice(ctx, deviceID, toolName, payload)
}

func (h *Hub) TTSStatus() (bool, int) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	slot := h.devices[DefaultMacDeviceID]
	if slot == nil || slot.conn == nil || slot.reg == nil {
		return false, 0
	}
	return slot.reg.TTSAvailable, slot.reg.TTSSampleRate
}

func (h *Hub) SubscribeTTS(streamID string) (<-chan TTSChunkEvent, func()) {
	ch := make(chan TTSChunkEvent, 64)
	h.mu.Lock()
	h.ttsSubs[streamID] = ch
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if cur, ok := h.ttsSubs[streamID]; ok && cur == ch {
			delete(h.ttsSubs, streamID)
		}
		h.mu.Unlock()
	}
}

func (h *Hub) deliverTTSEvent(streamID string, ev TTSChunkEvent) {
	h.mu.RLock()
	ch := h.ttsSubs[streamID]
	h.mu.RUnlock()
	if ch == nil {
		return
	}
	select {
	case ch <- ev:
	case <-time.After(150 * time.Millisecond):
	}
}

func (h *Hub) sendAgentFrame(deviceID string, msg map[string]any) error {
	deviceID = normalizeDeviceID(deviceID)
	h.mu.RLock()
	slot := h.devices[deviceID]
	var conn *websocket.Conn
	if slot != nil {
		conn = slot.conn
	}
	h.mu.RUnlock()
	if slot == nil || conn == nil {
		return deviceOfflineError(deviceID)
	}
	slot.writeMu.Lock()
	defer slot.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return conn.WriteJSON(msg)
}

func (h *Hub) sendAgentBinaryFrame(deviceID, streamID string, flags uint16, data []byte) error {
	if streamID == "" || len(data) == 0 {
		return nil
	}
	deviceID = normalizeDeviceID(deviceID)
	h.mu.RLock()
	slot := h.devices[deviceID]
	var conn *websocket.Conn
	if slot != nil {
		conn = slot.conn
	}
	h.mu.RUnlock()
	if slot == nil || conn == nil {
		return deviceOfflineError(deviceID)
	}

	frame := make([]byte, 18+len(data))
	n := len(streamID)
	if n > 16 {
		n = 16
	}
	copy(frame[:16], streamID[:n])
	binary.BigEndian.PutUint16(frame[16:18], flags)
	copy(frame[18:], data)

	slot.writeMu.Lock()
	defer slot.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return conn.WriteMessage(websocket.BinaryMessage, frame)
}

func (h *Hub) SendTTSRequest(streamID string, seq int, text string, isFinal bool) error {
	return h.sendAgentFrame(DefaultMacDeviceID, map[string]any{
		"type":     "tts_request",
		"streamId": streamID,
		"seq":      seq,
		"text":     text,
		"isFinal":  isFinal,
	})
}

func (h *Hub) SendTTSCancel(streamID string) error {
	if streamID == "" {
		return nil
	}
	return h.sendAgentFrame(DefaultMacDeviceID, map[string]any{
		"type":     "tts_cancel",
		"streamId": streamID,
	})
}

func (h *Hub) VNCStatusForDevice(deviceID string) (connected bool, vncAvailable bool) {
	deviceID = normalizeDeviceID(deviceID)
	h.mu.RLock()
	defer h.mu.RUnlock()
	slot := h.devices[deviceID]
	if slot == nil || slot.conn == nil {
		return false, false
	}
	if slot.reg == nil {
		return true, false
	}
	return true, slot.reg.VNCAvailable
}

func (h *Hub) VNCStatus() (macConnected bool, vncAvailable bool) {
	return h.VNCStatusForDevice(DefaultMacDeviceID)
}

func (h *Hub) OpenVNCForDevice(deviceID, streamID string) (<-chan VNCEvent, func(), error) {
	deviceID = normalizeDeviceID(deviceID)
	ch := make(chan VNCEvent, 256)
	h.mu.Lock()
	h.vncSubs[streamID] = vncSubEntry{deviceID: deviceID, ch: ch}
	h.mu.Unlock()

	cleanup := func() {
		h.mu.Lock()
		if cur, ok := h.vncSubs[streamID]; ok && cur.ch == ch {
			delete(h.vncSubs, streamID)
		}
		h.mu.Unlock()
	}

	if err := h.sendAgentFrame(deviceID, map[string]any{
		"type":     "vnc_open",
		"streamId": streamID,
	}); err != nil {
		cleanup()
		return nil, func() {}, err
	}
	return ch, cleanup, nil
}

func (h *Hub) OpenVNC(streamID string) (<-chan VNCEvent, func(), error) {
	return h.OpenVNCForDevice(DefaultMacDeviceID, streamID)
}

func (h *Hub) SendVNCDataForDevice(deviceID, streamID string, data []byte) error {
	return h.sendAgentBinaryFrame(deviceID, streamID, FrameFlagVNCData, data)
}

func (h *Hub) SendVNCData(streamID string, data []byte) error {
	deviceID := DefaultMacDeviceID
	h.mu.RLock()
	if sub, ok := h.vncSubs[streamID]; ok && sub.deviceID != "" {
		deviceID = sub.deviceID
	}
	h.mu.RUnlock()
	return h.SendVNCDataForDevice(deviceID, streamID, data)
}

func (h *Hub) CloseVNCForDevice(deviceID, streamID string) error {
	if streamID == "" {
		return nil
	}
	return h.sendAgentFrame(deviceID, map[string]any{
		"type":     "vnc_close",
		"streamId": streamID,
	})
}

func (h *Hub) CloseVNC(streamID string) error {
	if streamID == "" {
		return nil
	}
	deviceID := DefaultMacDeviceID
	h.mu.RLock()
	if sub, ok := h.vncSubs[streamID]; ok && sub.deviceID != "" {
		deviceID = sub.deviceID
	}
	h.mu.RUnlock()
	return h.CloseVNCForDevice(deviceID, streamID)
}

func (h *Hub) deliverVNCEvent(streamID string, ev VNCEvent) {
	h.mu.RLock()
	sub, ok := h.vncSubs[streamID]
	h.mu.RUnlock()
	if !ok || sub.ch == nil {
		return
	}
	// Never drop a mid-stream RFB chunk; apply bounded backpressure and close on stall.
	select {
	case sub.ch <- ev:
	case <-time.After(5 * time.Second):
		h.mu.Lock()
		if cur, exists := h.vncSubs[streamID]; exists && cur.ch == sub.ch {
			delete(h.vncSubs, streamID)
		}
		h.mu.Unlock()
		_ = h.CloseVNCForDevice(sub.deviceID, streamID)
	}
}

func (h *Hub) SubscribePTY(streamID string) <-chan PTYEvent {
	ch := make(chan PTYEvent, 256)
	h.mu.Lock()
	h.ptySubs[streamID] = &ptySubEntry{ch: ch}
	h.mu.Unlock()
	return ch
}

func (h *Hub) UnsubscribePTY(streamID string) {
	h.mu.Lock()
	delete(h.ptySubs, streamID)
	h.mu.Unlock()
}

func (h *Hub) OpenPTY(deviceID, streamID string, cols, rows int, shell string) error {
	deviceID = normalizeDeviceID(deviceID)
	h.mu.Lock()
	if sub, ok := h.ptySubs[streamID]; ok {
		sub.deviceID = deviceID
	}
	h.mu.Unlock()

	msg := map[string]any{
		"type":     "pty_open",
		"streamId": streamID,
		"cols":     cols,
		"rows":     rows,
	}
	if strings.TrimSpace(shell) != "" {
		msg["shell"] = strings.TrimSpace(shell)
	}
	return h.sendAgentFrame(deviceID, msg)
}

func (h *Hub) SendPTYInput(deviceID, streamID string, data []byte) error {
	return h.sendAgentBinaryFrame(deviceID, streamID, FrameFlagPTYData, data)
}

func (h *Hub) ResizePTY(deviceID, streamID string, cols, rows int) error {
	return h.sendAgentFrame(deviceID, map[string]any{
		"type":     "pty_resize",
		"streamId": streamID,
		"cols":     cols,
		"rows":     rows,
	})
}

func (h *Hub) ClosePTY(deviceID, streamID, reason string) error {
	if streamID == "" {
		return nil
	}
	msg := map[string]any{
		"type":     "pty_close",
		"streamId": streamID,
	}
	if strings.TrimSpace(reason) != "" {
		msg["reason"] = strings.TrimSpace(reason)
	}
	return h.sendAgentFrame(deviceID, msg)
}

func (h *Hub) deliverPTYEvent(streamID string, ev PTYEvent) {
	h.mu.RLock()
	sub := h.ptySubs[streamID]
	var ch chan PTYEvent
	devID := ""
	if sub != nil {
		ch = sub.ch
		devID = sub.deviceID
	}
	h.mu.RUnlock()
	if ch == nil {
		return
	}
	select {
	case ch <- ev:
	case <-time.After(5 * time.Second):
		h.mu.Lock()
		if cur := h.ptySubs[streamID]; cur != nil && cur.ch == ch {
			delete(h.ptySubs, streamID)
		}
		h.mu.Unlock()
		if devID != "" {
			_ = h.ClosePTY(devID, streamID, "stream_stalled")
		}
	}
}

func (h *Hub) failSlotPending(slot *deviceSlot, reason string) {
	if slot == nil {
		return
	}
	h.mu.Lock()
	for id, p := range slot.pending {
		delete(slot.pending, id)
		select {
		case p.ch <- rpcResult{err: errors.New(reason)}:
		default:
		}
	}

	var subs []TTSChunkEvent
	var subChans []chan TTSChunkEvent
	if slot.deviceID == DefaultMacDeviceID {
		subs = make([]TTSChunkEvent, 0, len(h.ttsSubs))
		subChans = make([]chan TTSChunkEvent, 0, len(h.ttsSubs))
		for sid, ch := range h.ttsSubs {
			subs = append(subs, TTSChunkEvent{StreamID: sid, Err: reason})
			subChans = append(subChans, ch)
			delete(h.ttsSubs, sid)
		}
	}

	var vncMsgs []VNCEvent
	var vncChans []chan VNCEvent
	for sid, sub := range h.vncSubs {
		if sub.deviceID == slot.deviceID {
			vncMsgs = append(vncMsgs, VNCEvent{StreamID: sid, Closed: true, Err: reason})
			vncChans = append(vncChans, sub.ch)
			delete(h.vncSubs, sid)
		}
	}

	var ptyMsgs []PTYEvent
	var ptyChans []chan PTYEvent
	for sid, sub := range h.ptySubs {
		if sub != nil && sub.deviceID == slot.deviceID {
			ptyMsgs = append(ptyMsgs, PTYEvent{StreamID: sid, Closed: true, Reason: reason, Err: reason})
			ptyChans = append(ptyChans, sub.ch)
			delete(h.ptySubs, sid)
		}
	}
	h.mu.Unlock()

	for i, ch := range subChans {
		select {
		case ch <- subs[i]:
		default:
		}
	}
	for i, ch := range vncChans {
		select {
		case ch <- vncMsgs[i]:
		default:
		}
	}
	for i, ch := range ptyChans {
		select {
		case ch <- ptyMsgs[i]:
		default:
		}
	}
}

func (h *Hub) DisconnectDevice(deviceID string) {
	cleanID := strings.TrimSpace(deviceID)
	if cleanID == "" {
		return
	}

	h.mu.Lock()
	slot := h.devices[cleanID]
	if slot == nil || slot.conn == nil {
		h.mu.Unlock()
		return
	}
	conn := slot.conn
	onDisconnect := h.hooks.OnDisconnect
	slot.conn = nil
	slot.reg = nil
	h.mu.Unlock()

	slot.writeMu.Lock()
	_ = conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "Device disconnected or token revoked"),
		time.Now().Add(2*time.Second),
	)
	slot.writeMu.Unlock()
	_ = conn.Close()

	h.failSlotPending(slot, fmt.Sprintf("Device agent %q disconnected.", cleanID))
	if onDisconnect != nil {
		onDisconnect(cleanID)
	}
}

func (h *Hub) touchLastSeen(deviceID, osName, arch string, capabilities []string) {
	devStore := h.DeviceStore()
	if devStore == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = devStore.TouchLastSeen(ctx, deviceID, osName, arch, capabilities)
}

func (h *Hub) HandleWS(w http.ResponseWriter, r *http.Request) {
	explicitDevID := strings.TrimSpace(r.URL.Query().Get("deviceId"))
	if explicitDevID == "" {
		explicitDevID = strings.TrimSpace(r.Header.Get("X-OpsDeck-Device-ID"))
	}
	devID := normalizeDeviceID(explicitDevID)

	devStore := h.DeviceStore()
	if devStore != nil {
		token := extractBearerToken(r.Header.Get("Authorization"))
		dev, err := devStore.AuthenticateDevice(r.Context(), devID, token, h.agentSecret)
		if err != nil {
			status := http.StatusUnauthorized
			if errors.Is(err, devices.ErrDeviceDisabled) {
				status = http.StatusForbidden
			}
			http.Error(w, "Unauthorized", status)
			return
		}
		devID = dev.ID
	} else if !h.verifySecret(r.Header.Get("Authorization")) {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[agent-hub] upgrade error: %v", err)
		return
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	h.mu.Lock()
	slot := h.getOrCreateSlotLocked(devID)
	old := slot.conn
	slot.conn = conn
	slot.lastSeenAt = &now
	slot.lastTouchAt = time.Now()
	h.mu.Unlock()

	if devStore != nil {
		go h.touchLastSeen(devID, "", "", nil)
	}

	if old != nil && old != conn {
		slot.writeMu.Lock()
		_ = old.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, "Replaced by newer agent connection"),
			time.Now().Add(2*time.Second),
		)
		slot.writeMu.Unlock()
		_ = old.Close()
	}

	_ = conn.SetReadDeadline(time.Now().Add(65 * time.Second))
	conn.SetPongHandler(func(string) error {
		ts := time.Now().UTC().Format(time.RFC3339Nano)
		h.mu.Lock()
		slot.lastSeenAt = &ts
		shouldTouch := time.Since(slot.lastTouchAt) >= 30*time.Second
		if shouldTouch {
			slot.lastTouchAt = time.Now()
		}
		targetID := slot.deviceID
		h.mu.Unlock()
		if devStore != nil && shouldTouch {
			go h.touchLastSeen(targetID, "", "", nil)
		}
		_ = conn.SetReadDeadline(time.Now().Add(65 * time.Second))
		return nil
	})

	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				slot.writeMu.Lock()
				err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
				slot.writeMu.Unlock()
				if err != nil {
					_ = conn.Close()
					return
				}
			}
		}
	}()

	for {
		msgType, raw, err := conn.ReadMessage()
		if err != nil {
			break
		}
		_ = conn.SetReadDeadline(time.Now().Add(65 * time.Second))
		ts := time.Now().UTC().Format(time.RFC3339Nano)
		h.mu.Lock()
		slot.lastSeenAt = &ts
		h.mu.Unlock()

		if msgType == websocket.BinaryMessage {
			if len(raw) >= 18 {
				sid := strings.TrimRight(string(raw[:16]), "\x00 ")
				flags := binary.BigEndian.Uint16(raw[16:18])
				payload := make([]byte, len(raw)-18)
				copy(payload, raw[18:])
				switch {
				case (flags & FrameFlagPTYData) != 0:
					h.deliverPTYEvent(sid, PTYEvent{
						StreamID: sid,
						Data:     payload,
					})
				case (flags & FrameFlagVNCData) != 0:
					h.deliverVNCEvent(sid, VNCEvent{
						StreamID: sid,
						Data:     payload,
					})
				default:
					h.deliverTTSEvent(sid, TTSChunkEvent{
						StreamID: sid,
						Flags:    flags,
						PCM:      payload,
					})
				}
			}
			continue
		}

		var msg struct {
			Type                   string                        `json:"type"`
			ReqID                  string                        `json:"reqId"`
			OK                     bool                          `json:"ok"`
			Error                  string                        `json:"error"`
			Data                   json.RawMessage               `json:"data"`
			Content                string                        `json:"content"`
			Host                   *domain.LocalHostInfo         `json:"host"`
			Docker                 *domain.DockerInventory       `json:"docker"`
			Ports                  []domain.PortEntry            `json:"ports"`
			HostServices           []domain.HostServiceInfo      `json:"hostServices"`
			Standby                *domain.StandbyDeviceSnapshot `json:"standby"`
			DeviceID               string                        `json:"deviceId"`
			Label                  string                        `json:"label"`
			OS                     string                        `json:"os"`
			Arch                   string                        `json:"arch"`
			Kind                   string                        `json:"kind"`
			Capabilities           []string                      `json:"capabilities"`
			Username               string                        `json:"username"`
			HomeDir                string                        `json:"homeDir"`
			TTSAvailable           bool                          `json:"ttsAvailable"`
			TTSSampleRate          int                           `json:"ttsSampleRate"`
			VNCAvailable           bool                          `json:"vncAvailable"`
			AccessibilityTrusted   bool                          `json:"accessibilityTrusted"`
			ScreenRecordingTrusted bool                          `json:"screenRecordingTrusted"`
			Tools                  []RemoteToolSpec              `json:"tools"`
			JobID                  string                        `json:"jobId"`
			SessionID              string                        `json:"sessionId"`
			Status                 string                        `json:"status"`
			Title                  string                        `json:"title"`
			Conversation           string                        `json:"conversationId"`
			Summary                string                        `json:"summary"`
			Output                 string                        `json:"output"`
			Timestamp              string                        `json:"timestamp"`
			StreamID               string                        `json:"streamId"`
			Shell                  string                        `json:"shell"`
			Cols                   int                           `json:"cols"`
			Rows                   int                           `json:"rows"`
			Reason                 string                        `json:"reason"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			log.Printf("[agent-hub] invalid message from %s: %v", slot.deviceID, err)
			continue
		}

		switch msg.Type {
		case "telemetry":
			h.mu.Lock()
			if msg.Host != nil {
				slot.macSnapshot.Host = msg.Host
			}
			if msg.Docker != nil {
				slot.macSnapshot.Docker = msg.Docker
			}
			if msg.Ports != nil {
				slot.macSnapshot.Ports = msg.Ports
			}
			if msg.HostServices != nil {
				slot.macSnapshot.HostServices = append([]domain.HostServiceInfo(nil), msg.HostServices...)
			}
			slot.macSnapshot.LastSeenAt = &ts
			shouldTouch := time.Since(slot.lastTouchAt) >= 30*time.Second
			if shouldTouch {
				slot.lastTouchAt = time.Now()
			}
			targetID := slot.deviceID
			h.mu.Unlock()
			if devStore != nil && shouldTouch {
				go h.touchLastSeen(targetID, "", "", nil)
			}
		case "standby_telemetry":
			if msg.Standby != nil {
				snap := *msg.Standby
				if snap.DeviceID == "" {
					snap.DeviceID = slot.deviceID
				}
				h.mu.Lock()
				slot.standbySnapshot = &snap
				shouldTouch := time.Since(slot.lastTouchAt) >= 30*time.Second
				if shouldTouch {
					slot.lastTouchAt = time.Now()
				}
				targetID := slot.deviceID
				h.mu.Unlock()
				if devStore != nil && shouldTouch {
					go h.touchLastSeen(targetID, "", "", nil)
				}
			}
		case "register_tools":
			regDevID := strings.TrimSpace(msg.DeviceID)
			if regDevID == "" {
				regDevID = slot.deviceID
			}
			// Do not allow an unverified client without deviceId query/header to impersonate another registered ID when devStore is active.
			if devStore != nil && explicitDevID == "" && regDevID != slot.deviceID {
				regDevID = slot.deviceID
			}
			reg := DeviceRegistration{
				DeviceID:               regDevID,
				Label:                  strings.TrimSpace(msg.Label),
				OS:                     strings.TrimSpace(msg.OS),
				Arch:                   strings.TrimSpace(msg.Arch),
				Kind:                   strings.TrimSpace(msg.Kind),
				Capabilities:           append([]string(nil), msg.Capabilities...),
				Username:               strings.TrimSpace(msg.Username),
				HomeDir:                strings.TrimSpace(msg.HomeDir),
				TTSAvailable:           msg.TTSAvailable,
				TTSSampleRate:          msg.TTSSampleRate,
				VNCAvailable:           msg.VNCAvailable,
				AccessibilityTrusted:   msg.AccessibilityTrusted,
				ScreenRecordingTrusted: msg.ScreenRecordingTrusted,
				Tools:                  append([]RemoteToolSpec(nil), msg.Tools...),
			}
			h.mu.Lock()
			if devStore == nil && explicitDevID == "" && regDevID != slot.deviceID {
				targetSlot := h.getOrCreateSlotLocked(regDevID)
				if targetSlot.conn == nil {
					if slot.conn == conn {
						slot.conn = nil
						slot.reg = nil
					}
					targetSlot.conn = conn
					targetSlot.lastSeenAt = &ts
					slot = targetSlot
					devID = regDevID
				}
			}
			slot.reg = &reg
			slot.lastTouchAt = time.Now()
			onRegister := h.hooks.OnRegister
			h.mu.Unlock()

			if devStore != nil {
				h.touchLastSeen(slot.deviceID, reg.OS, reg.Arch, msg.Capabilities)
			}
			log.Printf("[agent-hub] registered device=%s os=%s arch=%s tools=%d tts=%v vnc=%v ax=%v sr=%v",
				reg.DeviceID, reg.OS, reg.Arch, len(reg.Tools), reg.TTSAvailable, reg.VNCAvailable, reg.AccessibilityTrusted, reg.ScreenRecordingTrusted)
			if onRegister != nil {
				onRegister(reg)
			}
		case "cmd_result", "tool_result":
			if msg.ReqID == "" {
				continue
			}
			h.mu.Lock()
			p, ok := slot.pending[msg.ReqID]
			if ok {
				delete(slot.pending, msg.ReqID)
			}
			h.mu.Unlock()
			if ok {
				if msg.OK {
					p.ch <- rpcResult{data: msg.Data, content: msg.Content}
				} else {
					errText := msg.Error
					if errText == "" {
						errText = "Agent command failed"
					}
					p.ch <- rpcResult{err: errors.New(errText)}
				}
			}
		case "job_event":
			evDevID := strings.TrimSpace(msg.DeviceID)
			if evDevID == "" {
				evDevID = slot.deviceID
			}
			ev := JobEvent{
				JobID:          msg.JobID,
				SessionID:      msg.SessionID,
				DeviceID:       evDevID,
				Status:         msg.Status,
				Title:          msg.Title,
				ConversationID: msg.Conversation,
				Summary:        msg.Summary,
				Output:         msg.Output,
				Error:          msg.Error,
				Timestamp:      msg.Timestamp,
			}
			h.mu.RLock()
			onJobEvent := h.hooks.OnJobEvent
			h.mu.RUnlock()
			if onJobEvent != nil {
				go onJobEvent(ev)
			}
		case "tts_end":
			if msg.StreamID != "" {
				h.deliverTTSEvent(msg.StreamID, TTSChunkEvent{StreamID: msg.StreamID, Done: true})
			}
		case "tts_error":
			if msg.StreamID != "" {
				errTxt := msg.Error
				if errTxt == "" {
					errTxt = "Agent TTS error"
				}
				h.deliverTTSEvent(msg.StreamID, TTSChunkEvent{StreamID: msg.StreamID, Err: errTxt})
			}
		case "vnc_ready":
			if msg.StreamID != "" {
				h.deliverVNCEvent(msg.StreamID, VNCEvent{StreamID: msg.StreamID, Ready: true})
			}
		case "vnc_closed":
			if msg.StreamID != "" {
				h.deliverVNCEvent(msg.StreamID, VNCEvent{StreamID: msg.StreamID, Closed: true, Err: msg.Error})
			}
		case "vnc_error":
			if msg.StreamID != "" {
				errTxt := msg.Error
				if errTxt == "" {
					errTxt = "Agent VNC error"
				}
				h.deliverVNCEvent(msg.StreamID, VNCEvent{StreamID: msg.StreamID, Closed: true, Err: errTxt})
			}
		case "pty_ready":
			if msg.StreamID != "" {
				h.deliverPTYEvent(msg.StreamID, PTYEvent{
					StreamID: msg.StreamID,
					Ready:    true,
					Shell:    msg.Shell,
					Cols:     msg.Cols,
					Rows:     msg.Rows,
				})
			}
		case "pty_close":
			if msg.StreamID != "" {
				h.deliverPTYEvent(msg.StreamID, PTYEvent{
					StreamID: msg.StreamID,
					Closed:   true,
					Reason:   msg.Reason,
				})
			}
		case "pty_error":
			if msg.StreamID != "" {
				errTxt := msg.Error
				if errTxt == "" {
					errTxt = "Agent PTY error"
				}
				h.deliverPTYEvent(msg.StreamID, PTYEvent{
					StreamID: msg.StreamID,
					Closed:   true,
					Reason:   errTxt,
					Err:      errTxt,
				})
			}
		}
	}

	close(done)
	_ = conn.Close()

	h.mu.Lock()
	isCurrent := slot.conn == conn
	disconnectedID := slot.deviceID
	onDisconnect := h.hooks.OnDisconnect
	if isCurrent {
		slot.conn = nil
		slot.reg = nil
	}
	h.mu.Unlock()

	if isCurrent {
		h.failSlotPending(slot, fmt.Sprintf("Device agent %q disconnected.", disconnectedID))
		if onDisconnect != nil {
			onDisconnect(disconnectedID)
		}
	}
}

func parseUptimeTextSeconds(raw *string) float64 {
	if raw == nil {
		return 0
	}
	s := strings.TrimSpace(strings.TrimPrefix(strings.ToLower(*raw), "up "))
	if s == "" {
		return 0
	}
	var total float64
	for _, tok := range strings.Fields(s) {
		switch {
		case strings.HasSuffix(tok, "d"):
			if n, err := strconv.ParseFloat(strings.TrimSuffix(tok, "d"), 64); err == nil {
				total += n * 86400
			}
		case strings.HasSuffix(tok, "h"):
			if n, err := strconv.ParseFloat(strings.TrimSuffix(tok, "h"), 64); err == nil {
				total += n * 3600
			}
		case strings.HasSuffix(tok, "m"):
			if n, err := strconv.ParseFloat(strings.TrimSuffix(tok, "m"), 64); err == nil {
				total += n * 60
			}
		case strings.HasSuffix(tok, "s"):
			if n, err := strconv.ParseFloat(strings.TrimSuffix(tok, "s"), 64); err == nil {
				total += n
			}
		}
	}
	return total
}

// NormalizeRemoteToLocalHost converts a RemoteServerInfo payload (local hub telemetry)
// into a uniform LocalHostInfo structure so all devices render consistently.
func NormalizeRemoteToLocalHost(remote *domain.RemoteServerInfo) *domain.LocalHostInfo {
	if remote == nil {
		return nil
	}
	hostname := remote.Alias
	if remote.Hostname != nil && strings.TrimSpace(*remote.Hostname) != "" {
		hostname = strings.TrimSpace(*remote.Hostname)
	}
	osVer := ""
	if remote.Kernel != nil {
		osVer = strings.TrimSpace(*remote.Kernel)
	}
	var cores int
	if remote.CPUCores != nil {
		cores = *remote.CPUCores
	}
	var load [3]float64
	if remote.LoadAvg != nil {
		load = *remote.LoadAvg
	}
	var memTotal, memUsed uint64
	var memPct float64
	if remote.MemoryTotalBytes != nil {
		memTotal = *remote.MemoryTotalBytes
	}
	if remote.MemoryUsedBytes != nil {
		memUsed = *remote.MemoryUsedBytes
	}
	if remote.MemoryUsedPercent != nil {
		memPct = *remote.MemoryUsedPercent
	}
	disks := make([]domain.DiskInfo, 0, 1)
	if remote.Disk != nil {
		disks = append(disks, *remote.Disk)
	}
	var lanIP *string
	if strings.TrimSpace(remote.Host) != "" {
		h := strings.TrimSpace(remote.Host)
		lanIP = &h
	}
	return &domain.LocalHostInfo{
		Hostname:          hostname,
		Model:             "Linux Server",
		OSVersion:         osVer,
		UptimeSeconds:     parseUptimeTextSeconds(remote.UptimeText),
		CPUCores:          cores,
		CPUUsagePercent:   remote.CPUUsagePercent,
		CPUUserPercent:    remote.CPUUserPercent,
		CPUSystemPercent:  remote.CPUSystemPercent,
		LoadAvg:           load,
		MemoryTotalBytes:  memTotal,
		MemoryUsedBytes:   memUsed,
		MemoryUsedPercent: memPct,
		Disks:             disks,
		Battery:           domain.BatteryInfo{Present: false, State: "AC", PowerSource: "AC Power"},
		Network:           domain.LocalNetworkInfo{LanIP: lanIP},
		CollectedAt:       remote.CollectedAt,
	}
}

// BuildManagedDevice combines persisted device metadata with live hub/local telemetry.
func BuildManagedDevice(dev devices.Device, hub *Hub, remote *domain.RemoteServerInfo, hubSSHAvailable bool) domain.ManagedDevice {
	caps := append([]string(nil), dev.Capabilities...)
	if caps == nil {
		caps = []string{}
	}
	tags := append([]string(nil), dev.Tags...)
	if tags == nil {
		tags = []string{}
	}

	md := domain.ManagedDevice{
		ID:                  dev.ID,
		Name:                dev.Name,
		Kind:                dev.Kind,
		OS:                  dev.OS,
		Arch:                dev.Arch,
		Transport:           dev.Transport,
		Capabilities:        caps,
		AlertOffline:        dev.AlertOffline,
		DiskThresholdGB:     dev.DiskThresholdGB,
		Enabled:             dev.Enabled,
		LegacySecretAllowed: dev.LegacySecretAllowed,
		HasDeviceToken:      dev.HasToken,
		Tags:                tags,
	}

	if dev.LastSeenAt != nil && !dev.LastSeenAt.IsZero() {
		ts := dev.LastSeenAt.UTC().Format(time.RFC3339Nano)
		md.LastSeenAt = &ts
	}

	if dev.Transport == devices.TransportLocal {
		if hubSSHAvailable && !containsCap(md.Capabilities, "terminal") {
			md.Capabilities = append(md.Capabilities, "terminal")
		}
		if remote != nil {
			md.Online = remote.Reachable
			md.Host = NormalizeRemoteToLocalHost(remote)
			dockerCopy := remote.Docker
			md.Docker = &dockerCopy
			if remote.Ports != nil {
				md.Ports = append([]domain.PortEntry(nil), remote.Ports...)
			} else {
				md.Ports = []domain.PortEntry{}
			}
			if remote.HostServices != nil {
				md.HostServices = append([]domain.HostServiceInfo(nil), remote.HostServices...)
			} else {
				md.HostServices = []domain.HostServiceInfo{}
			}
			if remote.CollectedAt != "" {
				ts := remote.CollectedAt
				md.LastSeenAt = &ts
			}
		} else {
			md.Online = true
		}
		return md
	}

	if hub == nil {
		return md
	}

	st := hub.DeviceStatus(dev.ID)
	md.Online = st.Connected
	if st.LastSeenAt != nil && *st.LastSeenAt != "" {
		md.LastSeenAt = st.LastSeenAt
	}

	if reg := hub.GetDeviceRegistration(dev.ID); reg != nil {
		if reg.OS != "" {
			md.OS = reg.OS
		}
		if reg.Arch != "" {
			md.Arch = reg.Arch
		}
		if reg.Kind != "" {
			md.Kind = reg.Kind
		}
		if len(reg.Capabilities) > 0 {
			md.Capabilities = append([]string(nil), reg.Capabilities...)
		} else if len(md.Capabilities) == 0 {
			md.Capabilities = inferCapabilitiesFromReg(reg)
		}
		md.VNCAvailable = reg.VNCAvailable
		md.TTSAvailable = reg.TTSAvailable
		md.AccessibilityTrusted = reg.AccessibilityTrusted
		md.ScreenRecordingTrusted = reg.ScreenRecordingTrusted
		md.ToolsCount = len(reg.Tools)
	}

	if dev.Kind == devices.KindStandby {
		info := hub.StandbyInfo(dev.ID)
		if info.Snapshot != nil {
			md.Standby = info.Snapshot
			if md.OS == "" && info.Snapshot.OSVersion != "" {
				md.OS = "android"
			}
			if md.Arch == "" && info.Snapshot.Arch != "" {
				md.Arch = info.Snapshot.Arch
			}
		}
		return md
	}

	snap := hub.GetDeviceSnapshot(dev.ID)
	md.Host = snap.Host
	md.Docker = snap.Docker
	if len(snap.Ports) > 0 {
		md.Ports = snap.Ports
	}
	if len(snap.HostServices) > 0 {
		md.HostServices = snap.HostServices
	}
	return md
}

func containsCap(caps []string, want string) bool {
	for _, c := range caps {
		if strings.EqualFold(strings.TrimSpace(c), want) {
			return true
		}
	}
	return false
}

func inferCapabilitiesFromReg(reg *DeviceRegistration) []string {
	if reg == nil {
		return []string{}
	}
	caps := []string{"telemetry"}
	add := func(c string) {
		if !containsCap(caps, c) {
			caps = append(caps, c)
		}
	}
	for _, t := range reg.Tools {
		switch t.Name {
		case "run_shell", "mac_run_shell":
			add("shell")
		case "desktop_observe_ui", "desktop_act", "desktop_list_windows", "mac_open_app_or_url":
			add("desktopControl")
		}
	}
	if reg.AccessibilityTrusted {
		add("desktopControl")
	}
	if reg.VNCAvailable {
		add("vnc")
	}
	if reg.TTSAvailable {
		add("tts")
	}
	return caps
}
