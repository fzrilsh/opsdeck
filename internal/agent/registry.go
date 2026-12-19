package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/agenthub"
)

const (
	MaxToolOutputChars        = 3500
	MaxDesktopToolOutputChars = 24000
)

func maxOutputCharsForTool(name string) int {
	switch name {
	case "desktop_observe_ui", "desktop_run_flow", "desktop_list_windows":
		return MaxDesktopToolOutputChars
	default:
		return MaxToolOutputChars
	}
}

type ToolExecFunc func(ctx context.Context, sessionID string, args json.RawMessage) (string, error)

type RegisteredTool struct {
	Spec    ToolSpec
	Handler ToolExecFunc
}

type ConfirmationRequest struct {
	ApprovalID string          `json:"approvalId"`
	SessionID  string          `json:"sessionId"`
	ToolName   string          `json:"toolName"`
	DeviceID   string          `json:"deviceId,omitempty"`
	Args       json.RawMessage `json:"args"`
	Summary    string          `json:"summary,omitempty"`
}

type ConfirmationDecision struct {
	Approved     bool
	OverrideArgs json.RawMessage
}

type pendingApproval struct {
	req ConfirmationRequest
	ch  chan ConfirmationDecision
}

type ToolRegistry struct {
	mu          sync.RWMutex
	builtins    map[string]RegisteredTool
	remote      map[string]RegisteredTool
	remoteByDev map[string]map[string]agenthub.RemoteToolSpec
	approvals   map[string]*pendingApproval
	media       *MediaStore
}

func NewToolRegistry() *ToolRegistry {
	return &ToolRegistry{
		builtins:    make(map[string]RegisteredTool),
		remote:      make(map[string]RegisteredTool),
		remoteByDev: make(map[string]map[string]agenthub.RemoteToolSpec),
		approvals:   make(map[string]*pendingApproval),
	}
}

func (r *ToolRegistry) SetMediaStore(media *MediaStore) {
	r.mu.Lock()
	r.media = media
	r.mu.Unlock()
}

func (r *ToolRegistry) RegisterBuiltin(spec ToolSpec, fn ToolExecFunc) {
	spec.Source = "builtin"
	if len(spec.ParametersSchema) == 0 {
		spec.ParametersSchema = json.RawMessage(`{"type":"object"}`)
	}
	r.mu.Lock()
	r.builtins[spec.Name] = RegisteredTool{Spec: spec, Handler: fn}
	r.mu.Unlock()
}

func (r *ToolRegistry) SyncRemoteDevice(reg agenthub.DeviceRegistration, hub *agenthub.Hub) {
	r.mu.Lock()
	defer r.mu.Unlock()

	devID := strings.TrimSpace(reg.DeviceID)
	if devID == "" {
		devID = agenthub.DefaultMacDeviceID
	}

	for k, v := range r.remote {
		if v.Spec.DeviceID == devID {
			delete(r.remote, k)
		}
	}
	devMap := make(map[string]agenthub.RemoteToolSpec, len(reg.Tools))
	for _, rt := range reg.Tools {
		devMap[rt.Name] = rt
	}
	r.remoteByDev[devID] = devMap

	for _, rt := range reg.Tools {
		toolName := rt.Name
		// Unified multi-device builtins handle routing across devices; do not shadow them.
		if _, isBuiltin := r.builtins[toolName]; isBuiltin {
			continue
		}
		registeredKey := toolName
		if existing, exists := r.remote[registeredKey]; exists && existing.Spec.DeviceID != devID {
			registeredKey = devID + "__" + toolName
		}
		spec := ToolSpec{
			Name:                 registeredKey,
			Description:          rt.Description,
			ParametersSchema:     rt.ParametersSchema,
			RequiresConfirmation: rt.RequiresConfirmation,
			Source:               "remote:" + devID,
			DeviceID:             devID,
		}
		if len(spec.ParametersSchema) == 0 {
			spec.ParametersSchema = json.RawMessage(`{"type":"object"}`)
		}
		capturedDev := devID
		capturedRemoteName := toolName
		r.remote[registeredKey] = RegisteredTool{
			Spec: spec,
			Handler: func(ctx context.Context, sessionID string, args json.RawMessage) (string, error) {
				payload := injectSessionID(args, sessionID)
				return hub.CallToolOnDevice(ctx, capturedDev, capturedRemoteName, payload)
			},
		}
	}
}

func (r *ToolRegistry) HasRemoteTool(deviceID, toolName string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m := r.remoteByDev[deviceID]
	if m == nil {
		return false
	}
	_, ok := m[toolName]
	return ok
}

func (r *ToolRegistry) ClearRemoteDevice(deviceID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if deviceID == "" {
		r.remote = make(map[string]RegisteredTool)
		r.remoteByDev = make(map[string]map[string]agenthub.RemoteToolSpec)
		return
	}
	delete(r.remoteByDev, deviceID)
	for k, v := range r.remote {
		if v.Spec.DeviceID == deviceID {
			delete(r.remote, k)
		}
	}
}

func (r *ToolRegistry) ListSpecs() []ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ToolSpec, 0, len(r.builtins)+len(r.remote))
	for _, t := range r.builtins {
		out = append(out, t.Spec)
	}
	for _, t := range r.remote {
		out = append(out, t.Spec)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (r *ToolRegistry) Get(name string) (RegisteredTool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if t, ok := r.remote[name]; ok {
		return t, true
	}
	t, ok := r.builtins[name]
	return t, ok
}

func (r *ToolRegistry) RequestConfirmation(
	ctx context.Context,
	sessionID string,
	toolName string,
	deviceID string,
	args json.RawMessage,
	summary string,
	onConfirmNeeded func(ConfirmationRequest),
) (approved bool, status string, finalArgs json.RawMessage, err error) {
	finalArgs = args
	if len(finalArgs) == 0 {
		finalArgs = json.RawMessage(`{}`)
	}
	req := ConfirmationRequest{
		ApprovalID: NewID("apr"),
		SessionID:  sessionID,
		ToolName:   toolName,
		DeviceID:   deviceID,
		Args:       finalArgs,
		Summary:    strings.TrimSpace(summary),
	}
	decisionCh := make(chan ConfirmationDecision, 1)
	r.mu.Lock()
	r.approvals[req.ApprovalID] = &pendingApproval{req: req, ch: decisionCh}
	r.mu.Unlock()

	if onConfirmNeeded != nil {
		onConfirmNeeded(req)
	}

	timer := time.NewTimer(2 * time.Minute)
	defer timer.Stop()

	select {
	case dec := <-decisionCh:
		if !dec.Approved {
			return false, "rejected", finalArgs, nil
		}
		if len(dec.OverrideArgs) > 0 {
			finalArgs = mergeJSONArgs(finalArgs, dec.OverrideArgs)
		}
		return true, "approved", finalArgs, nil
	case <-timer.C:
		r.mu.Lock()
		delete(r.approvals, req.ApprovalID)
		r.mu.Unlock()
		return false, "timeout", finalArgs, nil
	case <-ctx.Done():
		r.mu.Lock()
		delete(r.approvals, req.ApprovalID)
		r.mu.Unlock()
		return false, "cancelled", finalArgs, ctx.Err()
	}
}

func (r *ToolRegistry) Execute(
	ctx context.Context,
	sessionID string,
	name string,
	args json.RawMessage,
	onConfirmNeeded func(ConfirmationRequest),
) (output string, status string, finalArgs json.RawMessage, att *MediaAttachment, err error) {
	output, status, finalArgs, att, _, err = r.ExecuteWithVision(ctx, sessionID, name, args, onConfirmNeeded)
	return output, status, finalArgs, att, err
}

func (r *ToolRegistry) ExecuteWithVision(
	ctx context.Context,
	sessionID string,
	name string,
	args json.RawMessage,
	onConfirmNeeded func(ConfirmationRequest),
) (output string, status string, finalArgs json.RawMessage, att *MediaAttachment, visionImg *PromptAttachment, err error) {
	tool, ok := r.Get(name)
	if !ok {
		return "", "error", args, nil, nil, fmt.Errorf("unknown tool: %s", name)
	}
	finalArgs = args
	if len(finalArgs) == 0 {
		finalArgs = json.RawMessage(`{}`)
	}

	if tool.Spec.RequiresConfirmation {
		confirmDevID := tool.Spec.DeviceID
		if confirmDevID == "" {
			var parsed struct {
				DeviceID string `json:"device_id"`
				Device   string `json:"device"`
			}
			if json.Unmarshal(finalArgs, &parsed) == nil {
				if strings.TrimSpace(parsed.DeviceID) != "" {
					confirmDevID = strings.TrimSpace(parsed.DeviceID)
				} else if strings.TrimSpace(parsed.Device) != "" {
					confirmDevID = strings.TrimSpace(parsed.Device)
				}
			}
			if confirmDevID == "" {
				confirmDevID = ActiveDeviceFromContext(ctx)
			}
		}
		approved, confStatus, updatedArgs, confErr := r.RequestConfirmation(
			ctx, sessionID, tool.Spec.Name, confirmDevID, finalArgs, "", onConfirmNeeded,
		)
		finalArgs = updatedArgs
		if !approved {
			switch confStatus {
			case "rejected":
				return "Action rejected by user.", "rejected", finalArgs, nil, nil, nil
			case "timeout":
				return "Action timed out waiting for user confirmation.", "timeout", finalArgs, nil, nil, nil
			default:
				return "Action cancelled before confirmation.", "cancelled", finalArgs, nil, nil, confErr
			}
		}
	}

	raw, execErr := tool.Handler(ctx, sessionID, finalArgs)
	if execErr != nil {
		return truncateText(execErr.Error(), MaxToolOutputChars), "error", finalArgs, nil, nil, execErr
	}

	if cleaned, vImg, ok := extractVisionOnlyMedia(raw); ok {
		return truncateText(strings.TrimSpace(cleaned), MaxToolOutputChars), "done", finalArgs, nil, vImg, nil
	}

	r.mu.RLock()
	media := r.media
	r.mu.RUnlock()
	if media != nil {
		cleaned, savedAtt, mediaErr := media.SaveFromToolOutput(raw)
		if mediaErr != nil {
			return truncateText(mediaErr.Error(), MaxToolOutputChars), "error", finalArgs, nil, nil, mediaErr
		}
		if savedAtt != nil {
			return truncateText(strings.TrimSpace(cleaned), MaxToolOutputChars), "done", finalArgs, savedAtt, nil, nil
		}
	}
	return truncateText(strings.TrimSpace(raw), maxOutputCharsForTool(name)), "done", finalArgs, nil, nil, nil
}

func (r *ToolRegistry) ResolveConfirmation(approvalID string, approved bool, overrideArgs json.RawMessage) error {
	r.mu.Lock()
	p, ok := r.approvals[approvalID]
	if ok {
		delete(r.approvals, approvalID)
	}
	r.mu.Unlock()
	if !ok {
		return errors.New("approval request not found or already expired")
	}
	select {
	case p.ch <- ConfirmationDecision{Approved: approved, OverrideArgs: overrideArgs}:
		return nil
	default:
		return errors.New("approval already resolved")
	}
}

func (r *ToolRegistry) ListPendingApprovals(sessionID string) []ConfirmationRequest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ConfirmationRequest, 0)
	for _, p := range r.approvals {
		if sessionID == "" || p.req.SessionID == sessionID {
			out = append(out, p.req)
		}
	}
	return out
}

func injectSessionID(args json.RawMessage, sessionID string) json.RawMessage {
	if sessionID == "" {
		return args
	}
	var m map[string]any
	if len(args) > 0 {
		if err := json.Unmarshal(args, &m); err != nil || m == nil {
			m = make(map[string]any)
		}
	} else {
		m = make(map[string]any)
	}
	if _, exists := m["session_id"]; !exists {
		m["session_id"] = sessionID
	}
	b, err := json.Marshal(m)
	if err != nil {
		return args
	}
	return b
}

func mergeJSONArgs(base, override json.RawMessage) json.RawMessage {
	var baseMap, overMap map[string]any
	if err := json.Unmarshal(base, &baseMap); err != nil || baseMap == nil {
		baseMap = make(map[string]any)
	}
	if err := json.Unmarshal(override, &overMap); err != nil || overMap == nil {
		return base
	}
	for k, v := range overMap {
		baseMap[k] = v
	}
	b, err := json.Marshal(baseMap)
	if err != nil {
		return base
	}
	return b
}

// extractVisionOnlyMedia strips top-level mediaBase64 payloads (e.g. desktop_observe_screen)
// into an internal PromptAttachment without writing user-visible chat attachments.
func extractVisionOnlyMedia(raw string) (string, *PromptAttachment, bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") || strings.Contains(trimmed, `"__opsdeck_media__"`) || !strings.Contains(trimmed, `"mediaBase64"`) {
		return raw, nil, false
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		return raw, nil, false
	}
	b64, _ := m["mediaBase64"].(string)
	if strings.TrimSpace(b64) == "" {
		return raw, nil, false
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil || len(data) == 0 || len(data) > maxMediaBytes {
		return raw, nil, false
	}
	mimeType, _ := m["mimeType"].(string)
	if strings.TrimSpace(mimeType) == "" {
		mimeType = "image/jpeg"
	}
	delete(m, "mediaBase64")
	cleanedBytes, err := json.Marshal(m)
	if err != nil {
		return raw, nil, false
	}
	img := &PromptAttachment{
		ID:        NewID("vis"),
		Filename:  "observe_screen.jpg",
		MimeType:  mimeType,
		Kind:      "image",
		SizeBytes: int64(len(data)),
		Data:      data,
	}
	return string(cleanedBytes), img, true
}
