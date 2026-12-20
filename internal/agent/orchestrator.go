package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/agenthub"
	"opsdeck/internal/devices"
	"opsdeck/internal/push"
)

type ctxKeyActiveDevice struct{}

func withActiveDeviceID(ctx context.Context, deviceID string) context.Context {
	trimmed := strings.TrimSpace(deviceID)
	if trimmed == "" {
		return ctx
	}
	return context.WithValue(ctx, ctxKeyActiveDevice{}, trimmed)
}

// ActiveDeviceFromContext returns the active UI device ID attached to ctx, if any.
func ActiveDeviceFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(ctxKeyActiveDevice{}).(string)
	return strings.TrimSpace(v)
}

const (
	maxToolLoopSteps    = 12
	maxDesktopLoopSteps = 20
)

type StreamEvent struct {
	Type string `json:"type"`
	Data any    `json:"data,omitempty"`
}

type activeTurnEntry struct {
	runID  string
	cancel context.CancelFunc
}

type Orchestrator struct {
	store          *Store
	pool           *ProviderPool
	memory         *MemoryManager
	flows          *FlowManager
	media          *MediaStore
	registry       *ToolRegistry
	hub            *agenthub.Hub
	devStore       *devices.Store
	hubDeviceID    string
	hubDeviceLabel string
	pushMgr        *push.Manager

	subMu       sync.RWMutex
	subscribers map[string]map[chan StreamEvent]struct{}

	turnMu        sync.Mutex
	activeCancels map[string]activeTurnEntry
}

func (o *Orchestrator) SetMediaStore(m *MediaStore) {
	o.media = m
}

func (o *Orchestrator) SetDeviceStore(devStore *devices.Store, hubID, hubLabel string) {
	o.devStore = devStore
	o.hubDeviceID = strings.TrimSpace(hubID)
	o.hubDeviceLabel = strings.TrimSpace(hubLabel)
}

func NewOrchestrator(
	store *Store,
	pool *ProviderPool,
	memory *MemoryManager,
	registry *ToolRegistry,
	hub *agenthub.Hub,
	pushMgr *push.Manager,
) *Orchestrator {
	return &Orchestrator{
		store:         store,
		pool:          pool,
		memory:        memory,
		flows:         NewFlowManager(store, pool),
		registry:      registry,
		hub:           hub,
		pushMgr:       pushMgr,
		subscribers:   make(map[string]map[chan StreamEvent]struct{}),
		activeCancels: make(map[string]activeTurnEntry),
	}
}

func (o *Orchestrator) registerActiveTurn(sessionID string, cancel context.CancelFunc) string {
	runID := NewID("run")
	o.turnMu.Lock()
	if prev, ok := o.activeCancels[sessionID]; ok && prev.cancel != nil {
		prev.cancel()
	}
	o.activeCancels[sessionID] = activeTurnEntry{runID: runID, cancel: cancel}
	o.turnMu.Unlock()
	return runID
}

func (o *Orchestrator) unregisterActiveTurn(sessionID, runID string) {
	o.turnMu.Lock()
	if cur, ok := o.activeCancels[sessionID]; ok && cur.runID == runID {
		delete(o.activeCancels, sessionID)
	}
	o.turnMu.Unlock()
}

func (o *Orchestrator) CancelSession(sessionID string) bool {
	o.turnMu.Lock()
	entry, ok := o.activeCancels[sessionID]
	if ok {
		delete(o.activeCancels, sessionID)
	}
	o.turnMu.Unlock()

	cancelled := false
	if ok && entry.cancel != nil {
		entry.cancel()
		cancelled = true
	}

	o.broadcast(sessionID, StreamEvent{
		Type: "desktop_target",
		Data: DesktopTargetEvent{Phase: "clear"},
	})

	if o.hub != nil {
		payload, _ := json.Marshal(map[string]string{"session_id": sessionID})
		for _, devID := range o.hub.ListOnlineDevices() {
			reg := o.hub.GetDeviceRegistration(devID)
			if reg != nil {
				supportsDesktop := reg.AccessibilityTrusted
				for _, t := range reg.Tools {
					if t.Name == "desktop_abort" {
						supportsDesktop = true
						break
					}
				}
				if !supportsDesktop && devID != agenthub.DefaultMacDeviceID {
					continue
				}
			} else if devID != agenthub.DefaultMacDeviceID {
				continue
			}
			_, _ = o.hub.CallTool(devID, "desktop_abort", payload, 3*time.Second)
		}
	}
	return cancelled
}

func (o *Orchestrator) Subscribe(sessionID string) (chan StreamEvent, func()) {
	ch := make(chan StreamEvent, 32)
	o.subMu.Lock()
	if o.subscribers[sessionID] == nil {
		o.subscribers[sessionID] = make(map[chan StreamEvent]struct{})
	}
	o.subscribers[sessionID][ch] = struct{}{}
	o.subMu.Unlock()

	return ch, func() {
		o.subMu.Lock()
		if set, ok := o.subscribers[sessionID]; ok {
			delete(set, ch)
			if len(set) == 0 {
				delete(o.subscribers, sessionID)
			}
		}
		o.subMu.Unlock()
		close(ch)
	}
}

func (o *Orchestrator) broadcast(sessionID string, ev StreamEvent) {
	o.subMu.RLock()
	set := o.subscribers[sessionID]
	targets := make([]chan StreamEvent, 0, len(set))
	for ch := range set {
		targets = append(targets, ch)
	}
	o.subMu.RUnlock()

	for _, ch := range targets {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (o *Orchestrator) HandleAsyncJobEvent(ev agenthub.JobEvent) {
	if ev.JobID == "" {
		return
	}
	job := AsyncJob{
		ID:             ev.JobID,
		SessionID:      ev.SessionID,
		DeviceID:       ev.DeviceID,
		ToolName:       "antigravity_send_prompt",
		ConversationID: ev.ConversationID,
		Title:          ev.Title,
		Status:         ev.Status,
		Summary:        ev.Summary,
		Output:         ev.Output,
		Error:          ev.Error,
	}
	_ = o.store.UpsertAsyncJob(job)

	if ev.SessionID != "" {
		o.broadcast(ev.SessionID, StreamEvent{
			Type: "job_update",
			Data: job,
		})
	}

	if ev.Status != "completed" && ev.Status != "failed" {
		return
	}

	label := ev.Title
	if label == "" {
		label = ev.ConversationID
	}
	if label == "" {
		label = ev.JobID
	}

	var body strings.Builder
	if ev.Status == "completed" {
		body.WriteString(fmt.Sprintf("Antigravity task selesai untuk `%s`.\n\n", label))
		if ev.Summary != "" {
			body.WriteString(ev.Summary)
		} else if ev.Output != "" {
			body.WriteString(truncateText(ev.Output, 1800))
		} else {
			body.WriteString("Execution completed cleanly.")
		}
	} else {
		body.WriteString(fmt.Sprintf("Antigravity task gagal untuk `%s`.\n\n", label))
		if ev.Error != "" {
			body.WriteString("Error: " + ev.Error)
		} else if ev.Summary != "" {
			body.WriteString(ev.Summary)
		}
	}

	if ev.SessionID != "" {
		if _, err := o.store.GetSession(ev.SessionID); err == nil {
			saved, err := o.store.AddMessage(Message{
				SessionID: ev.SessionID,
				Role:      "assistant",
				Content:   body.String(),
				ModelUsed: "antigravity-async",
			})
			if err == nil {
				o.broadcast(ev.SessionID, StreamEvent{
					Type: "message_appended",
					Data: saved,
				})
			}
		}
	}

	if o.pushMgr != nil && o.pushMgr.GetSubscriptionCount() > 0 {
		pushTitle := "Antigravity: " + label + " selesai"
		if ev.Status == "failed" {
			pushTitle = "Antigravity: " + label + " gagal"
		}
		pushBody := ev.Summary
		if pushBody == "" {
			pushBody = ev.Error
		}
		if pushBody == "" {
			pushBody = "Buka OpsDeck Agent tab untuk lihat hasilnya."
		}
		targetURL := "/?tab=agent"
		if ev.SessionID != "" {
			targetURL += "&session=" + ev.SessionID
		}
		_, _ = o.pushMgr.SendToAll(push.Payload{
			Title: pushTitle,
			Body:  truncateText(pushBody, 180),
			Tag:   "agent-job:" + ev.JobID,
			URL:   targetURL,
		})
	}
}

func (o *Orchestrator) RunChatTurn(
	ctx context.Context,
	sessionID string,
	userText string,
	tierChoice string,
	attachmentIDs []string,
	desktopMode string,
	emit func(StreamEvent),
) (Message, error) {
	return o.RunChatTurnWithDevice(ctx, sessionID, userText, tierChoice, attachmentIDs, desktopMode, "", emit)
}

// ChatMention represents a structured @mention passed from the chat composer.
type ChatMention struct {
	Kind     string `json:"kind"`               // "device" | "container"
	ID       string `json:"id"`                 // device ID or container name
	Label    string `json:"label,omitempty"`
	DeviceID string `json:"deviceId,omitempty"` // hosting device ID
}

func sanitizeMentions(raw []ChatMention) []ChatMention {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]ChatMention, 0, len(raw))
	for _, m := range raw {
		kind := strings.ToLower(strings.TrimSpace(m.Kind))
		if kind != "device" && kind != "container" {
			continue
		}
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		deviceID := strings.TrimSpace(m.DeviceID)
		if kind == "device" && deviceID == "" {
			deviceID = id
		}
		label := strings.TrimSpace(m.Label)
		if label == "" {
			label = id
		}
		key := kind + ":" + strings.ToLower(deviceID) + ":" + strings.ToLower(id)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, ChatMention{
			Kind:     kind,
			ID:       id,
			Label:    label,
			DeviceID: deviceID,
		})
		if len(out) >= 12 {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func resolveMentionEffectiveDeviceID(mentions []ChatMention, fallback string) string {
	uniq := make(map[string]string, len(mentions))
	for _, m := range mentions {
		target := strings.TrimSpace(m.DeviceID)
		if m.Kind == "device" && target == "" {
			target = strings.TrimSpace(m.ID)
		}
		if target == "" {
			continue
		}
		low := strings.ToLower(target)
		if _, exists := uniq[low]; !exists {
			uniq[low] = target
		}
	}
	if len(uniq) == 1 {
		for _, id := range uniq {
			return id
		}
	}
	return strings.TrimSpace(fallback)
}

func (o *Orchestrator) RunChatTurnWithDevice(
	ctx context.Context,
	sessionID string,
	userText string,
	tierChoice string,
	attachmentIDs []string,
	desktopMode string,
	activeDeviceID string,
	emit func(StreamEvent),
) (Message, error) {
	return o.RunChatTurnWithMentions(ctx, sessionID, userText, tierChoice, attachmentIDs, desktopMode, activeDeviceID, nil, emit)
}

func (o *Orchestrator) RunChatTurnWithMentions(
	ctx context.Context,
	sessionID string,
	userText string,
	tierChoice string,
	attachmentIDs []string,
	desktopMode string,
	activeDeviceID string,
	mentions []ChatMention,
	emit func(StreamEvent),
) (Message, error) {
	return o.runTurn(ctx, sessionID, userText, tierChoice, attachmentIDs, desktopMode, activeDeviceID, mentions, false, emit, nil)
}

func (o *Orchestrator) RunVoiceTurn(
	ctx context.Context,
	sessionID string,
	userText string,
	tierChoice string,
	emit func(StreamEvent),
	onSentence func(seq int, sentence string, isFinal bool),
) (Message, error) {
	return o.runTurn(ctx, sessionID, userText, tierChoice, nil, DesktopModeAutoSafe, "", nil, true, emit, onSentence)
}

func (o *Orchestrator) resolveTargetDeviceOS(ctx context.Context, activeDeviceID string) string {
	id := strings.TrimSpace(activeDeviceID)
	if id != "" {
		if o.hub != nil {
			if reg := o.hub.GetDeviceRegistration(id); reg != nil && strings.TrimSpace(reg.OS) != "" {
				return strings.ToLower(strings.TrimSpace(reg.OS))
			}
		}
		if o.devStore != nil {
			if dev, err := o.devStore.GetDevice(ctx, id); err == nil && strings.TrimSpace(dev.OS) != "" {
				return strings.ToLower(strings.TrimSpace(dev.OS))
			}
		}
	}
	// If only one desktopControl-capable device is connected, use its OS.
	if o.hub != nil {
		var desktopOS string
		count := 0
		for _, cid := range o.hub.ListOnlineDevices() {
			reg := o.hub.GetDeviceRegistration(cid)
			if reg == nil {
				continue
			}
			hasDesktop := reg.AccessibilityTrusted
			for _, c := range reg.Capabilities {
				if strings.EqualFold(c, "desktopControl") {
					hasDesktop = true
					break
				}
			}
			if hasDesktop {
				count++
				desktopOS = strings.ToLower(strings.TrimSpace(reg.OS))
				if desktopOS == "" && cid == agenthub.DefaultMacDeviceID {
					desktopOS = "darwin"
				}
			}
		}
		if count == 1 && desktopOS != "" {
			return desktopOS
		}
	}
	return ""
}

func (o *Orchestrator) runTurn(
	ctx context.Context,
	sessionID string,
	userText string,
	tierChoice string,
	attachmentIDs []string,
	desktopMode string,
	activeDeviceID string,
	mentions []ChatMention,
	voiceMode bool,
	emit func(StreamEvent),
	onSentence func(seq int, sentence string, isFinal bool),
) (Message, error) {
	if emit == nil {
		emit = func(StreamEvent) {}
	}
	emitBoth := func(ev StreamEvent) {
		emit(ev)
		o.broadcast(sessionID, ev)
	}

	sess, err := o.store.GetSession(sessionID)
	if err != nil {
		return Message{}, errors.New("session not found")
	}

	trimmed := strings.TrimSpace(userText)
	if trimmed == "" && len(attachmentIDs) == 0 {
		return Message{}, errors.New("message content or attachment is required")
	}

	cleanMentions := sanitizeMentions(mentions)
	effectiveDeviceID := resolveMentionEffectiveDeviceID(cleanMentions, activeDeviceID)

	turnCtx, cancelTurn := context.WithCancel(ctx)
	if effectiveDeviceID != "" {
		turnCtx = withActiveDeviceID(turnCtx, effectiveDeviceID)
	}
	defer cancelTurn()
	runID := o.registerActiveTurn(sessionID, cancelTurn)
	defer o.unregisterActiveTurn(sessionID, runID)
	defer func() {
		emitBoth(StreamEvent{
			Type: "desktop_target",
			Data: DesktopTargetEvent{Phase: "clear"},
		})
	}()

	var userAttachments []MediaAttachment
	if len(attachmentIDs) > 0 {
		if o.media == nil {
			const msg = "File attachments are unavailable because media store is not initialized."
			emit(StreamEvent{Type: "error", Data: map[string]string{"error": msg}})
			return Message{}, errors.New(msg)
		}
		var aerr error
		userAttachments, aerr = o.media.ResolveAttachments(attachmentIDs)
		if aerr != nil {
			emit(StreamEvent{Type: "error", Data: map[string]string{"error": aerr.Error()}})
			return Message{}, aerr
		}
	}

	modelTier := TierT2Default
	switch strings.ToLower(strings.TrimSpace(tierChoice)) {
	case "deep", "t3", "heavy", strings.ToLower(TierT3Heavy):
		modelTier = TierT3Heavy
		if sess.Tier != "deep" {
			_ = o.store.UpdateSession(sessionID, "", "deep")
		}
	case "fast", "t2", strings.ToLower(TierT2Default):
		modelTier = TierT2Default
		if sess.Tier != "fast" {
			_ = o.store.UpdateSession(sessionID, "", "fast")
		}
	default:
		if sess.Tier == "deep" {
			modelTier = TierT3Heavy
		}
	}

	userMsg, err := o.store.AddMessage(Message{
		SessionID:   sessionID,
		Role:        "user",
		Content:     trimmed,
		Attachments: userAttachments,
	})
	if err != nil {
		return Message{}, err
	}
	emit(StreamEvent{Type: "user_saved", Data: userMsg})

	searchSeed := trimmed
	if searchSeed == "" && len(userAttachments) > 0 {
		searchSeed = "Analyze attached file " + userAttachments[0].Filename
	}
	if sess.Title == "New conversation" || sess.Title == "" {
		go o.generateSessionTitle(sessionID, searchSeed)
	}

	emit(StreamEvent{Type: "status", Data: map[string]string{"phase": "context"}})

	memories, _ := o.memory.Search(turnCtx, searchSeed, 3)
	targetOS := o.resolveTargetDeviceOS(turnCtx, effectiveDeviceID)
	var matchedFlows []DesktopFlow
	if o.flows != nil {
		candidates, _ := o.flows.Search(turnCtx, searchSeed, 6)
		for _, f := range candidates {
			if targetOS != "" && f.OS != "" && !strings.EqualFold(f.OS, targetOS) {
				continue
			}
			matchedFlows = append(matchedFlows, f)
			if len(matchedFlows) >= 3 {
				break
			}
		}
	}
	cfg := LoadConfigSnapshot(o.store)
	dState := newDesktopTurnState(desktopMode)
	systemPrompt := o.buildSystemPromptWithMentions(memories, matchedFlows, dState.mode, cfg.SystemInstructions, effectiveDeviceID, cleanMentions)
	if voiceMode {
		systemPrompt += "\nVoice call mode active:\n" +
			"- Reply in natural, conversational Bahasa Indonesia (or match the user's language) in 1 to 2 short sentences.\n" +
			"- Keep each sentence concise (ideally under 12 words) with natural commas and periods for speech pacing.\n" +
			"- Round long decimals to at most 2 decimal places (for example write \"$0.98\" or \"0,98 dolar\", NEVER spell out digits word-by-word like \"nol koma sembilan tujuh sembilan lima\").\n" +
			"- Keep service and host names natural (PR Bot, OpsDeck, MacBook, neolite).\n" +
			"- Never use Markdown formatting, bullet lists, asterisks, backticks, URLs, or code blocks.\n"
	}
	tools := o.registry.ListSpecs()

	history, err := o.store.ListMessages(sessionID, 16)
	if err != nil {
		return Message{}, err
	}
	conv := toProviderMessages(history)
	if len(userAttachments) > 0 && o.media != nil {
		promptAtts := make([]PromptAttachment, 0, len(userAttachments))
		for _, meta := range userAttachments {
			if data, fullMeta, rerr := o.media.ReadWithMeta(meta.ID); rerr == nil {
				promptAtts = append(promptAtts, PromptAttachment{
					ID:        fullMeta.ID,
					Filename:  fullMeta.Filename,
					MimeType:  fullMeta.MimeType,
					Kind:      fullMeta.Kind,
					SizeBytes: fullMeta.SizeBytes,
					Data:      data,
				})
			}
		}
		if len(promptAtts) > 0 {
			attached := false
			for i := len(conv) - 1; i >= 0; i-- {
				if conv[i].Role == "user" {
					conv[i].Content = trimmed
					conv[i].Attachments = promptAtts
					attached = true
					break
				}
			}
			if !attached {
				conv = append(conv, ChatMessage{
					Role:        "user",
					Content:     trimmed,
					Attachments: promptAtts,
				})
			}
		}
	}

	var lastAssistant Message
	var turnAttachments []MediaAttachment
	totalSentenceSeq := 0
	maxSteps := maxToolLoopSteps

	for step := 0; step < maxSteps; step++ {
		if turnCtx.Err() != nil {
			o.recordPendingHealFailure(dState)
			emit(StreamEvent{Type: "error", Data: map[string]string{"error": "Cancelled by user.", "code": "CANCELLED"}})
			return Message{}, turnCtx.Err()
		}

		emit(StreamEvent{Type: "status", Data: map[string]string{"phase": "thinking", "tier": modelTier}})

		var streamer *SentenceStreamer
		if onSentence != nil {
			streamer = &SentenceStreamer{}
		}

		streamToken := func(delta string) {
			emit(StreamEvent{Type: "token", Data: map[string]string{"delta": delta}})
			if streamer != nil {
				for _, sent := range streamer.Push(delta) {
					totalSentenceSeq++
					onSentence(totalSentenceSeq, sent, false)
				}
			}
		}

		res, err := o.pool.StreamChat(turnCtx, modelTier, systemPrompt, conv, tools, streamToken)
		if err != nil {
			o.recordPendingHealFailure(dState)
			code := ""
			msgErr := err.Error()
			if errors.Is(err, context.Canceled) || turnCtx.Err() != nil {
				code = "CANCELLED"
				msgErr = "Cancelled by user."
			}
			payload := map[string]string{"error": msgErr}
			if code != "" {
				payload["code"] = code
			}
			emit(StreamEvent{Type: "error", Data: payload})
			return Message{}, err
		}

		// Recover automatically if a model stopped abnormally mid-answer (e.g. MAX_TOKENS,
		// MALFORMED_FUNCTION_CALL, OTHER, SAFETY, or empty non-tool output).
		if len(res.ToolCalls) == 0 && (isAbnormalFinishReason(res.FinishReason) || strings.TrimSpace(res.Content) == "") {
			log.Printf("[agent] abnormal finish detected model=%s finishReason=%q outChars=%d; attempting recovery",
				res.ModelUsed, res.FinishReason, len(res.Content))
			contConv := append([]ChatMessage(nil), conv...)
			if strings.TrimSpace(res.Content) != "" {
				contConv = append(contConv,
					ChatMessage{Role: "assistant", Content: res.Content},
					ChatMessage{Role: "user", Content: "Lanjutkan jawaban Anda persis dari bagian terakhir yang terpotong tanpa mengulang kalimat yang sudah ditulis."},
				)
			}
			contRes, contErr := o.pool.StreamChat(turnCtx, modelTier, systemPrompt, contConv, nil, streamToken)
			if contErr == nil && strings.TrimSpace(contRes.Content) != "" {
				if res.Content != "" && !strings.HasSuffix(res.Content, " ") && !strings.HasSuffix(res.Content, "\n") &&
					!strings.HasPrefix(contRes.Content, " ") && !strings.HasPrefix(contRes.Content, "\n") &&
					!strings.HasPrefix(contRes.Content, ".") && !strings.HasPrefix(contRes.Content, ",") {
					res.Content += " "
				}
				res.Content += contRes.Content
				if contRes.ModelUsed != "" {
					res.ModelUsed = contRes.ModelUsed
				}
				res.FinishReason = contRes.FinishReason
			}
		}

		msgToSave := Message{
			SessionID: sessionID,
			Role:      "assistant",
			Content:   res.Content,
			ModelUsed: res.ModelUsed,
			ToolCalls: res.ToolCalls,
		}
		if len(res.ToolCalls) == 0 && len(turnAttachments) > 0 {
			msgToSave.Attachments = append([]MediaAttachment(nil), turnAttachments...)
		}

		// Save assistant turn (both plain answer or tool-calling turn)
		savedAssistant, err := o.store.AddMessage(msgToSave)
		if err != nil {
			return Message{}, err
		}
		lastAssistant = savedAssistant

		if len(res.ToolCalls) == 0 {
			if onSentence != nil && streamer != nil {
				rem := streamer.Flush()
				if rem != "" || totalSentenceSeq > 0 {
					totalSentenceSeq++
					onSentence(totalSentenceSeq, rem, true)
				}
			}
			if !dState.userRejected && !dState.guardStopped && !dState.userTakeover && !dState.screenLocked && turnCtx.Err() == nil {
				o.finalizeDesktopFlows(turnCtx, sessionID, trimmed, dState, targetOS, emitBoth)
			} else {
				o.recordPendingHealFailure(dState)
			}
			emit(StreamEvent{Type: "done", Data: savedAssistant})
			return savedAssistant, nil
		}
		if streamer != nil {
			if pre := streamer.Flush(); pre != "" && onSentence != nil {
				totalSentenceSeq++
				onSentence(totalSentenceSeq, pre, false)
			}
		}

		// Append assistant message with tool calls to live conversation state
		conv = append(conv, ChatMessage{
			Role:      "assistant",
			Content:   res.Content,
			ToolCalls: res.ToolCalls,
		})

		updatedCalls := make([]ToolCallRecord, len(res.ToolCalls))
		copy(updatedCalls, res.ToolCalls)

		var guardReason string
		for idx, tc := range res.ToolCalls {
			if isDesktopToolName(tc.Name) || tc.Name == "open_app_or_url" {
				dState.usedDesktopTools = true
				maxSteps = maxDesktopLoopSteps
			}

			emit(StreamEvent{
				Type: "tool_start",
				Data: map[string]any{
					"id":   tc.ID,
					"name": tc.Name,
					"args": tc.Args,
				},
			})

			toolOut, toolStatus, finalArgs, att, toolImages := o.executeToolWithDesktopGuards(
				turnCtx, sessionID, tc, dState, emit, emitBoth,
			)
			updatedCalls[idx].Status = toolStatus
			updatedCalls[idx].Args = finalArgs
			updatedCalls[idx].Result = truncateText(toolOut, 600)

			emit(StreamEvent{
				Type: "tool_done",
				Data: map[string]any{
					"id":     tc.ID,
					"name":   tc.Name,
					"status": toolStatus,
					"result": truncateText(toolOut, 800),
				},
			})
			if att != nil {
				turnAttachments = append(turnAttachments, *att)
				emit(StreamEvent{Type: "media_attached", Data: att})
			}

			// Persist tool result turn for conversation continuity
			_, _ = o.store.AddMessage(Message{
				SessionID:  sessionID,
				Role:       "tool",
				Content:    toolOut,
				ToolCallID: tc.ID,
				ModelUsed:  tc.Name,
			})

			conv = append(conv, ChatMessage{
				Role:       "tool",
				Content:    toolOut,
				Images:     toolImages,
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
			})

			if turnCtx.Err() != nil {
				o.recordPendingHealFailure(dState)
				lastAssistant.ToolCalls = updatedCalls
				_ = o.updateMessageToolCalls(savedAssistant.ID, updatedCalls)
				emit(StreamEvent{Type: "error", Data: map[string]string{"error": "Cancelled by user.", "code": "CANCELLED"}})
				return Message{}, turnCtx.Err()
			}
			if dState.userTakeover {
				guardReason = "Desktop automation paused because physical mouse or keyboard input was detected."
				break
			}
			if dState.consecutiveIdenticalAct >= 4 {
				guardReason = "Desktop automation stopped after 4 consecutive identical actions to prevent a loop."
				break
			}
			if dState.consecutiveNoProgress >= 3 {
				guardReason = "Desktop automation stopped after 3 consecutive actions produced no screen change."
				break
			}
		}
		lastAssistant.ToolCalls = updatedCalls
		_ = o.updateMessageToolCalls(savedAssistant.ID, updatedCalls)

		if guardReason != "" {
			dState.guardStopped = true
			o.recordPendingHealFailure(dState)
			guardedMsg, _ := o.store.AddMessage(Message{
				SessionID:   sessionID,
				Role:        "assistant",
				Content:     guardReason,
				ModelUsed:   modelTier,
				Attachments: turnAttachments,
			})
			emit(StreamEvent{Type: "done", Data: guardedMsg})
			return guardedMsg, nil
		}
	}

	o.recordPendingHealFailure(dState)
	fallback, _ := o.store.AddMessage(Message{
		SessionID:   sessionID,
		Role:        "assistant",
		Content:     "Tool step limit reached while checking live systems. Please refine the request.",
		ModelUsed:   modelTier,
		Attachments: turnAttachments,
	})
	emit(StreamEvent{Type: "done", Data: fallback})
	return fallback, nil
}

func (o *Orchestrator) executeToolWithDesktopGuards(
	ctx context.Context,
	sessionID string,
	tc ToolCallRecord,
	dState *desktopTurnState,
	emit func(StreamEvent),
	emitBoth func(StreamEvent),
) (toolOut string, toolStatus string, finalArgs json.RawMessage, att *MediaAttachment, toolImages []PromptAttachment) {
	finalArgs = tc.Args
	if len(finalArgs) == 0 {
		finalArgs = json.RawMessage(`{}`)
	}

	onConfirmNeeded := func(req ConfirmationRequest) {
		emit(StreamEvent{Type: "confirmation_required", Data: req})
		o.broadcast(sessionID, StreamEvent{Type: "confirmation_required", Data: req})
	}

	toolSpec, hasSpec := o.registry.Get(tc.Name)
	deviceID := ""
	if hasSpec {
		deviceID = toolSpec.Spec.DeviceID
	}
	if deviceID == "" {
		var devArg struct {
			DeviceID string `json:"device_id"`
			Device   string `json:"device"`
		}
		if json.Unmarshal(finalArgs, &devArg) == nil {
			if strings.TrimSpace(devArg.DeviceID) != "" {
				deviceID = strings.TrimSpace(devArg.DeviceID)
			} else if strings.TrimSpace(devArg.Device) != "" {
				deviceID = strings.TrimSpace(devArg.Device)
			}
		}
		if deviceID == "" {
			deviceID = ActiveDeviceFromContext(ctx)
		}
	}

	switch tc.Name {
	case "mac_open_app_or_url", "open_app_or_url":
		var openArgs struct {
			Target string `json:"target"`
			App    string `json:"app"`
		}
		_ = json.Unmarshal(finalArgs, &openArgs)
		label := openArgs.Target
		if label == "" {
			label = openArgs.App
		}
		if label != "" {
			emitBoth(StreamEvent{
				Type: "status",
				Data: map[string]string{"phase": "waiting_app", "detail": fmt.Sprintf("Waiting for %s to finish launching...", label)},
			})
		}

		var activeApprovalID string
		var vImg *PromptAttachment
		toolOut, toolStatus, finalArgs, att, vImg, _ = o.registry.ExecuteWithVision(ctx, sessionID, tc.Name, finalArgs, func(req ConfirmationRequest) {
			activeApprovalID = req.ApprovalID
			onConfirmNeeded(req)
		})
		if activeApprovalID != "" {
			o.broadcast(sessionID, StreamEvent{
				Type: "confirmation_resolved",
				Data: map[string]string{"approvalId": activeApprovalID, "status": toolStatus},
			})
		}
		if vImg != nil {
			toolImages = append(toolImages, *vImg)
		}
		if toolStatus == "rejected" {
			dState.userRejected = true
		} else if toolStatus == "done" {
			var res struct {
				AppName      string `json:"appName"`
				BundleID     string `json:"bundleId"`
				FrontmostApp string `json:"frontmostApp"`
				Ready        *bool  `json:"ready"`
				ScreenLocked *bool  `json:"screenLocked"`
			}
			_ = json.Unmarshal([]byte(toolOut), &res)
			locked := false
			if res.ScreenLocked != nil {
				locked = *res.ScreenLocked
			} else {
				locked = isLockScreenApp(res.FrontmostApp, "")
			}
			if locked {
				dState.screenLocked = true
				if res.FrontmostApp != "" {
					dState.lastFrontmostApp = res.FrontmostApp
				}
			} else {
				appName := res.AppName
				if appName == "" {
					appName = label
				}
				if appName != "" {
					dState.lastFrontmostApp = appName
				}
				if res.BundleID != "" {
					dState.lastFrontmostBundleID = res.BundleID
				}
				if res.Ready == nil || *res.Ready {
					dState.screenLocked = false
					dState.trace = append(dState.trace, desktopTraceStep{
						Step: DesktopFlowStep{
							Action: "open_app",
							App:    appName,
						},
						AppName:     appName,
						AppBundleID: res.BundleID,
					})
				}
			}
		}
		return toolOut, toolStatus, finalArgs, att, toolImages

	case "desktop_observe_ui":
		var obsArgs struct {
			WaitForApp string `json:"wait_for_app"`
		}
		_ = json.Unmarshal(finalArgs, &obsArgs)
		if obsArgs.WaitForApp != "" {
			emitBoth(StreamEvent{
				Type: "status",
				Data: map[string]string{"phase": "waiting_app", "detail": fmt.Sprintf("Waiting for %s...", obsArgs.WaitForApp)},
			})
		}
		emitBoth(StreamEvent{
			Type: "desktop_target",
			Data: DesktopTargetEvent{Action: "desktop_observe_ui", Phase: "observing"},
		})

		var vImg *PromptAttachment
		toolOut, toolStatus, finalArgs, att, vImg, _ = o.registry.ExecuteWithVision(ctx, sessionID, tc.Name, finalArgs, onConfirmNeeded)
		if vImg != nil {
			toolImages = append(toolImages, *vImg)
		}
		if toolStatus == "done" {
			dState.absorbUISnapshot(toolOut)
			var obs struct {
				ScreenLocked *bool `json:"screenLocked"`
			}
			_ = json.Unmarshal([]byte(toolOut), &obs)
			if obs.ScreenLocked != nil {
				dState.screenLocked = *obs.ScreenLocked
			} else if isLockScreenApp(dState.lastFrontmostApp, dState.lastFrontmostBundleID) {
				dState.screenLocked = true
			} else if dState.lastFrontmostApp != "" {
				dState.screenLocked = false
			}
		}
		return toolOut, toolStatus, finalArgs, att, toolImages

	case "desktop_list_windows":
		var vImg *PromptAttachment
		toolOut, toolStatus, finalArgs, att, vImg, _ = o.registry.ExecuteWithVision(ctx, sessionID, tc.Name, finalArgs, onConfirmNeeded)
		if vImg != nil {
			toolImages = append(toolImages, *vImg)
		}
		if toolStatus == "done" {
			dState.absorbUISnapshot(toolOut)
		}
		return toolOut, toolStatus, finalArgs, att, toolImages

	case "desktop_act":
		var actArgs desktopActArgs
		_ = json.Unmarshal(finalArgs, &actArgs)
		if strings.EqualFold(actArgs.Action, "focus_window") && actArgs.App != "" {
			emitBoth(StreamEvent{
				Type: "status",
				Data: map[string]string{"phase": "waiting_app", "detail": fmt.Sprintf("Waiting for %s...", actArgs.App)},
			})
		}

		var elemPtr *ObservedUIElement
		if actArgs.Ref != "" {
			if el, ok := dState.lastElementsByRef[actArgs.Ref]; ok {
				elCopy := el
				elemPtr = &elCopy
			}
		}

		var targetBounds *NormBounds
		if elemPtr != nil && elemPtr.BoundsNorm != nil {
			bCopy := *elemPtr.BoundsNorm
			targetBounds = &bCopy
		} else if actArgs.X != nil && actArgs.Y != nil {
			targetBounds = &NormBounds{X: *actArgs.X - 0.02, Y: *actArgs.Y - 0.02, W: 0.04, H: 0.04}
		}
		targetLabel := actArgs.Label
		if targetLabel == "" {
			targetLabel = actArgs.TargetLabel
		}
		if targetLabel == "" && elemPtr != nil {
			targetLabel = elemPtr.Label
			if targetLabel == "" {
				targetLabel = elemPtr.Placeholder
			}
		}
		if targetLabel == "" {
			targetLabel = actArgs.Action
		}

		risky, riskReason := classifyDesktopActRisk(dState.mode, actArgs, elemPtr, dState.lastFrontmostApp, dState.lastFrontmostBundleID)
		if risky {
			emitBoth(StreamEvent{
				Type: "desktop_target",
				Data: DesktopTargetEvent{
					BoundsNorm: targetBounds,
					Label:      targetLabel,
					Action:     actArgs.Action,
					Phase:      "confirm_pending",
				},
			})
			var activeApprovalID string
			approved, confStatus, updatedArgs, _ := o.registry.RequestConfirmation(
				ctx, sessionID, tc.Name, deviceID, finalArgs, riskReason, func(req ConfirmationRequest) {
					activeApprovalID = req.ApprovalID
					onConfirmNeeded(req)
				},
			)
			if activeApprovalID != "" {
				o.broadcast(sessionID, StreamEvent{
					Type: "confirmation_resolved",
					Data: map[string]string{"approvalId": activeApprovalID, "status": confStatus},
				})
			}
			finalArgs = updatedArgs
			if !approved {
				emitBoth(StreamEvent{Type: "desktop_target", Data: DesktopTargetEvent{Phase: "clear"}})
				if confStatus == "rejected" {
					dState.userRejected = true
					return "Action rejected by user.", "rejected", finalArgs, nil, nil
				}
				if confStatus == "timeout" {
					return "Action timed out waiting for user confirmation.", "timeout", finalArgs, nil, nil
				}
				return "Action cancelled before confirmation.", "cancelled", finalArgs, nil, nil
			}
			_ = json.Unmarshal(finalArgs, &actArgs)
		}

		// Track consecutive identical desktop_act calls
		sig := desktopActSignature(actArgs)
		if sig == dState.lastDesktopActSig {
			dState.consecutiveIdenticalAct++
		} else {
			dState.lastDesktopActSig = sig
			dState.consecutiveIdenticalAct = 1
		}

		if strings.ToLower(strings.TrimSpace(actArgs.Action)) != "wait" {
			emitBoth(StreamEvent{
				Type: "desktop_target",
				Data: DesktopTargetEvent{
					BoundsNorm: targetBounds,
					Label:      targetLabel,
					Action:     actArgs.Action,
					Phase:      "acting",
				},
			})
		}

		var activeApprovalID string
		var vImg *PromptAttachment
		toolOut, toolStatus, finalArgs, att, vImg, _ = o.registry.ExecuteWithVision(ctx, sessionID, tc.Name, finalArgs, func(req ConfirmationRequest) {
			activeApprovalID = req.ApprovalID
			onConfirmNeeded(req)
		})
		if activeApprovalID != "" {
			o.broadcast(sessionID, StreamEvent{
				Type: "confirmation_resolved",
				Data: map[string]string{"approvalId": activeApprovalID, "status": toolStatus},
			})
		}
		if vImg != nil {
			toolImages = append(toolImages, *vImg)
		}
		if toolStatus == "rejected" {
			dState.userRejected = true
		}

		var actRes struct {
			OK                bool             `json:"ok"`
			Action            string           `json:"action"`
			ScreenChanged     *bool            `json:"screenChanged"`
			PausedByUser      bool             `json:"pausedByUser"`
			TargetBoundsNorm  *NormBounds      `json:"targetBoundsNorm"`
			TargetLabel       string           `json:"targetLabel"`
			Locator           *SemanticLocator `json:"locator"`
			FrontmostApp      string           `json:"frontmostApp"`
			FrontmostBundleID string           `json:"frontmostBundleId"`
			BundleID          string           `json:"bundleId"`
			ScreenLocked      *bool            `json:"screenLocked"`
			DeltaUI           *struct {
				FrontmostApp      string `json:"frontmostApp"`
				FrontmostBundleID string `json:"frontmostBundleId"`
				ScreenLocked      *bool  `json:"screenLocked"`
			} `json:"deltaUI"`
		}
		_ = json.Unmarshal([]byte(toolOut), &actRes)

		if actRes.FrontmostApp != "" {
			dState.lastFrontmostApp = actRes.FrontmostApp
		} else if actRes.DeltaUI != nil && actRes.DeltaUI.FrontmostApp != "" {
			dState.lastFrontmostApp = actRes.DeltaUI.FrontmostApp
		}
		if actRes.FrontmostBundleID != "" {
			dState.lastFrontmostBundleID = actRes.FrontmostBundleID
		} else if actRes.BundleID != "" {
			dState.lastFrontmostBundleID = actRes.BundleID
		} else if actRes.DeltaUI != nil && actRes.DeltaUI.FrontmostBundleID != "" {
			dState.lastFrontmostBundleID = actRes.DeltaUI.FrontmostBundleID
		}

		lockedPtr := actRes.ScreenLocked
		if lockedPtr == nil && actRes.DeltaUI != nil {
			lockedPtr = actRes.DeltaUI.ScreenLocked
		}
		locked := false
		if lockedPtr != nil {
			locked = *lockedPtr
		} else {
			locked = isLockScreenApp(dState.lastFrontmostApp, dState.lastFrontmostBundleID)
		}

		if actRes.TargetBoundsNorm != nil {
			lbl := actRes.TargetLabel
			if lbl == "" {
				lbl = targetLabel
			}
			emitBoth(StreamEvent{
				Type: "desktop_target",
				Data: DesktopTargetEvent{
					BoundsNorm: actRes.TargetBoundsNorm,
					Label:      lbl,
					Action:     actArgs.Action,
					Phase:      "acting",
				},
			})
		}

		if actRes.PausedByUser {
			dState.userTakeover = true
			return toolOut, toolStatus, finalArgs, att, toolImages
		}

		actLower := strings.ToLower(strings.TrimSpace(actArgs.Action))
		if actLower != "wait" {
			if actRes.ScreenChanged != nil && !*actRes.ScreenChanged {
				dState.consecutiveNoProgress++
			} else if actRes.ScreenChanged != nil && *actRes.ScreenChanged {
				dState.consecutiveNoProgress = 0
			}
		}

		if locked {
			dState.screenLocked = true
			var rawObj map[string]any
			if json.Unmarshal([]byte(toolOut), &rawObj) == nil && rawObj != nil {
				rawObj["screenLocked"] = true
				rawObj["warning"] = "Target workstation screen is locked (loginwindow). Do not claim the action succeeded; inform the user to unlock the screen."
				if enriched, merr := json.MarshalIndent(rawObj, "", "  "); merr == nil {
					toolOut = string(enriched)
				}
			}
		} else if toolStatus == "done" && actLower != "wait" {
			if dState.lastFrontmostApp != "" {
				dState.screenLocked = false
			}
			loc := actRes.Locator
			if loc == nil && elemPtr != nil {
				loc = elemPtr.ToSemanticLocator(dState.lastFrontmostBundleID)
			}
			if loc != nil && loc.AppBundleID == "" && dState.lastFrontmostBundleID != "" {
				loc.AppBundleID = dState.lastFrontmostBundleID
			}
			step := DesktopFlowStep{
				Action:       actLower,
				App:          actArgs.App,
				Locator:      loc,
				TextTemplate: actArgs.Text,
				Chord:        append([]string(nil), actArgs.Chord...),
				Direction:    actArgs.Direction,
				Amount:       actArgs.Amount,
				Delta:        actArgs.Delta,
				ClearFirst:   actArgs.ClearFirst,
				Risky:        risky,
				Note:         actArgs.Note,
			}
			rawLbl := targetLabel
			if loc != nil && loc.Label != "" {
				rawLbl = loc.Label
			}
			traceItem := desktopTraceStep{
				Step:        step,
				AppName:     dState.lastFrontmostApp,
				AppBundleID: dState.lastFrontmostBundleID,
				RawText:     actArgs.Text,
				RawLabel:    rawLbl,
			}
			dState.trace = append(dState.trace, traceItem)
			if dState.healPending != nil {
				dState.healPending.healedSteps = append(dState.healPending.healedSteps, traceItem)
			}
		}
		return toolOut, toolStatus, finalArgs, att, toolImages

	case "desktop_run_flow":
		var flowArgs struct {
			FlowID       string            `json:"flow_id"`
			App          string            `json:"app"`
			Steps        []DesktopFlowStep `json:"steps"`
			Params       map[string]string `json:"params"`
			ApproveRisky bool              `json:"approve_risky"`
			StartIndex   int               `json:"start_index"`
		}
		_ = json.Unmarshal(finalArgs, &flowArgs)
		// Never allow LLM-supplied approve_risky=true to bypass server-side confirmation.
		finalArgs = mergeJSONArgs(finalArgs, json.RawMessage(`{"approve_risky":false}`))
		flowArgs.ApproveRisky = false

		var loadedFlow DesktopFlow
		var hasLoadedFlow bool
		if flowArgs.FlowID != "" {
			if f, err := o.store.GetDesktopFlow(flowArgs.FlowID); err == nil {
				loadedFlow = f
				hasLoadedFlow = true
				if len(flowArgs.Steps) == 0 {
					var rawMap map[string]any
					if err := json.Unmarshal(finalArgs, &rawMap); err != nil || rawMap == nil {
						rawMap = make(map[string]any)
					}
					rawMap["steps"] = f.Steps
					if flowArgs.App == "" && f.AppName != "" {
						rawMap["app"] = f.AppName
						flowArgs.App = f.AppName
					}
					if b, merr := json.Marshal(rawMap); merr == nil {
						finalArgs = b
					}
					flowArgs.Steps = f.Steps
				}
				if len(loadedFlow.Params) > 0 {
					var missing []string
					for _, reqParam := range loadedFlow.Params {
						if strings.TrimSpace(flowArgs.Params[reqParam]) == "" {
							missing = append(missing, reqParam)
						}
					}
					if len(missing) > 0 {
						return fmt.Sprintf("Saved flow %q (%s) requires params %v, but missing %v. Provide all required params or use desktop_observe_ui + desktop_act directly.", loadedFlow.Name, loadedFlow.ID, loadedFlow.Params, missing), "error", finalArgs, nil, nil
					}
				}
			} else if len(flowArgs.Steps) == 0 {
				return fmt.Sprintf("Saved desktop flow %q was not found.", flowArgs.FlowID), "error", finalArgs, nil, nil
			}
		}

		if dState.mode == DesktopModeStepConfirm {
			var activeApprovalID string
			summary := fmt.Sprintf("Run desktop flow (%d steps)", len(flowArgs.Steps))
			if hasLoadedFlow {
				summary = fmt.Sprintf("Run flow %q (%d steps)", loadedFlow.Name, len(loadedFlow.Steps))
			}
			approved, confStatus, updatedArgs, _ := o.registry.RequestConfirmation(
				ctx, sessionID, tc.Name, deviceID, finalArgs, summary, func(req ConfirmationRequest) {
					activeApprovalID = req.ApprovalID
					onConfirmNeeded(req)
				},
			)
			if activeApprovalID != "" {
				o.broadcast(sessionID, StreamEvent{
					Type: "confirmation_resolved",
					Data: map[string]string{"approvalId": activeApprovalID, "status": confStatus},
				})
			}
			finalArgs = updatedArgs
			if !approved {
				if confStatus == "rejected" {
					dState.userRejected = true
					return "Flow rejected by user.", "rejected", finalArgs, nil, nil
				}
				return "Flow confirmation " + confStatus + ".", confStatus, finalArgs, nil, nil
			}
		}

		if flowArgs.App != "" {
			emitBoth(StreamEvent{
				Type: "status",
				Data: map[string]string{"phase": "waiting_app", "detail": fmt.Sprintf("Running flow in %s...", flowArgs.App)},
			})
		}

		var vImg *PromptAttachment
		toolOut, toolStatus, finalArgs, att, vImg, _ = o.registry.ExecuteWithVision(ctx, sessionID, tc.Name, finalArgs, onConfirmNeeded)
		if vImg != nil {
			toolImages = append(toolImages, *vImg)
		}

		for pauseIter := 0; pauseIter < 5 && toolStatus == "done"; pauseIter++ {
			var flowRes struct {
				OK                 bool        `json:"ok"`
				Status             string      `json:"status"`
				CompletedSteps     int         `json:"completedSteps"`
				PendingStepIndex   int         `json:"pendingStepIndex"`
				PendingStepSummary string      `json:"pendingStepSummary"`
				TargetBoundsNorm   *NormBounds `json:"targetBoundsNorm"`
				TargetLabel        string      `json:"targetLabel"`
				FailedStepIndex    int         `json:"failedStepIndex"`
				PausedByUser       bool        `json:"pausedByUser"`
			}
			if err := json.Unmarshal([]byte(toolOut), &flowRes); err != nil {
				break
			}
			if flowRes.PausedByUser {
				dState.userTakeover = true
				break
			}
			if flowRes.Status == "confirm_risky" {
				emitBoth(StreamEvent{
					Type: "desktop_target",
					Data: DesktopTargetEvent{
						BoundsNorm: flowRes.TargetBoundsNorm,
						Label:      flowRes.TargetLabel,
						Action:     "confirm_risky",
						Phase:      "confirm_pending",
					},
				})
				confirmPayload, _ := json.Marshal(map[string]any{
					"flow_id":            flowArgs.FlowID,
					"pendingStepIndex":   flowRes.PendingStepIndex,
					"pendingStepSummary": flowRes.PendingStepSummary,
					"targetLabel":        flowRes.TargetLabel,
					"params":             flowArgs.Params,
				})
				confirmSummary := flowRes.PendingStepSummary
				if len(flowArgs.Params) > 0 {
					keys := make([]string, 0, len(flowArgs.Params))
					for k := range flowArgs.Params {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					pairs := make([]string, 0, len(keys))
					for _, k := range keys {
						v := truncateText(flowArgs.Params[k], 80)
						pairs = append(pairs, fmt.Sprintf("%s=%q", k, v))
					}
					confirmSummary += " (params: " + strings.Join(pairs, ", ") + ")"
				}
				var activeApprovalID string
				approved, confStatus, overrideArgs, _ := o.registry.RequestConfirmation(
					ctx, sessionID, tc.Name, deviceID, confirmPayload, confirmSummary, func(req ConfirmationRequest) {
						activeApprovalID = req.ApprovalID
						onConfirmNeeded(req)
					},
				)
				if activeApprovalID != "" {
					o.broadcast(sessionID, StreamEvent{
						Type: "confirmation_resolved",
						Data: map[string]string{"approvalId": activeApprovalID, "status": confStatus},
					})
				}
				if !approved {
					emitBoth(StreamEvent{Type: "desktop_target", Data: DesktopTargetEvent{Phase: "clear"}})
					if confStatus == "rejected" {
						dState.userRejected = true
						return "Flow risky step rejected by user: " + flowRes.PendingStepSummary, "rejected", finalArgs, att, toolImages
					}
					return "Flow risky step " + confStatus + ": " + flowRes.PendingStepSummary, confStatus, finalArgs, att, toolImages
				}

				emitBoth(StreamEvent{
					Type: "desktop_target",
					Data: DesktopTargetEvent{
						BoundsNorm: flowRes.TargetBoundsNorm,
						Label:      flowRes.TargetLabel,
						Action:     "desktop_run_flow",
						Phase:      "acting",
					},
				})
				resumePatch, _ := json.Marshal(map[string]any{
					"approve_risky": true,
					"start_index":   flowRes.PendingStepIndex,
				})
				finalArgs = mergeJSONArgs(finalArgs, resumePatch)
				if len(overrideArgs) > 0 {
					var om map[string]any
					if err := json.Unmarshal(overrideArgs, &om); err == nil {
						if p, ok := om["params"]; ok {
							if pPatch, merr := json.Marshal(map[string]any{"params": p}); merr == nil {
								finalArgs = mergeJSONArgs(finalArgs, pPatch)
							}
						}
					}
				}
				toolOut, toolStatus, finalArgs, att, vImg, _ = o.registry.ExecuteWithVision(ctx, sessionID, tc.Name, finalArgs, onConfirmNeeded)
				if vImg != nil {
					toolImages = append(toolImages, *vImg)
				}
				continue
			}
			if flowRes.Status == "needs_heal" {
				dState.absorbUISnapshot(toolOut)
				if flowArgs.FlowID != "" && hasLoadedFlow {
					dState.healPending = &healTracker{
						flowID:          flowArgs.FlowID,
						failedStepIndex: flowRes.FailedStepIndex,
						baseFlow:        loadedFlow,
						params:          flowArgs.Params,
					}
				}
			} else if flowRes.OK && flowArgs.FlowID != "" {
				dState.executedFlowIDs = append(dState.executedFlowIDs, flowArgs.FlowID)
			}
			break
		}
		return toolOut, toolStatus, finalArgs, att, toolImages

	default:
		var activeApprovalID string
		var vImg *PromptAttachment
		toolOut, toolStatus, finalArgs, att, vImg, _ = o.registry.ExecuteWithVision(ctx, sessionID, tc.Name, finalArgs, func(req ConfirmationRequest) {
			activeApprovalID = req.ApprovalID
			onConfirmNeeded(req)
		})
		if activeApprovalID != "" {
			o.broadcast(sessionID, StreamEvent{
				Type: "confirmation_resolved",
				Data: map[string]string{"approvalId": activeApprovalID, "status": toolStatus},
			})
		}
		if toolStatus == "rejected" {
			dState.userRejected = true
		}
		if vImg != nil {
			toolImages = append(toolImages, *vImg)
		} else if att != nil && att.Kind == "image" && o.media != nil {
			attachImage := tc.Name == "desktop_observe_screen"
			if tc.Name == "mac_take_screenshot" || tc.Name == "take_screenshot" {
				gReady, _ := o.pool.ConfiguredProviders()
				attachImage = gReady
			}
			if attachImage {
				if data, fullMeta, rerr := o.media.ReadWithMeta(att.ID); rerr == nil {
					toolImages = append(toolImages, PromptAttachment{
						ID:        fullMeta.ID,
						Filename:  fullMeta.Filename,
						MimeType:  fullMeta.MimeType,
						Kind:      fullMeta.Kind,
						SizeBytes: fullMeta.SizeBytes,
						Data:      data,
					})
				}
			}
		}
		return toolOut, toolStatus, finalArgs, att, toolImages
	}
}

func (o *Orchestrator) recordPendingHealFailure(dState *desktopTurnState) {
	if o.store == nil || dState == nil || dState.healPending == nil || dState.healPending.flowID == "" {
		return
	}
	_ = o.store.IncrementDesktopFlowOutcome(dState.healPending.flowID, false)
	dState.healPending = nil
}

func (o *Orchestrator) finalizeDesktopFlows(
	ctx context.Context,
	sessionID string,
	userPrompt string,
	dState *desktopTurnState,
	targetOS string,
	emitBoth func(StreamEvent),
) {
	if o.flows == nil || dState == nil {
		return
	}
	for _, fid := range dState.executedFlowIDs {
		_ = o.store.IncrementDesktopFlowOutcome(fid, true)
	}
	if dState.healPending != nil && dState.healPending.flowID != "" && len(dState.healPending.healedSteps) > 0 {
		patched := buildPatchedFlowSteps(
			dState.healPending.baseFlow,
			dState.healPending.failedStepIndex,
			dState.healPending.healedSteps,
			dState.healPending.params,
		)
		if saved, err := o.flows.PatchHealedFlow(ctx, dState.healPending.flowID, patched, dState.healPending.baseFlow.Params); err == nil && saved.ID != "" {
			emitBoth(StreamEvent{
				Type: "flow_saved",
				Data: FlowSavedEvent{
					ID:        saved.ID,
					Name:      saved.Name,
					AppName:   saved.AppName,
					StepCount: saved.StepCount,
					Updated:   true,
				},
			})
		}
		return
	}
	if len(dState.trace) >= 2 {
		if saved, updated, err := o.flows.DistillAndSave(ctx, userPrompt, dState.trace); err == nil && saved.ID != "" {
			if cleanOS := strings.ToLower(strings.TrimSpace(targetOS)); cleanOS != "" && !strings.EqualFold(saved.OS, cleanOS) {
				saved.OS = cleanOS
				if resaved, uerr := o.store.UpsertDesktopFlow(saved, nil); uerr == nil {
					saved = resaved
				}
			}
			emitBoth(StreamEvent{
				Type: "flow_saved",
				Data: FlowSavedEvent{
					ID:        saved.ID,
					Name:      saved.Name,
					AppName:   saved.AppName,
					StepCount: saved.StepCount,
					Updated:   updated,
				},
			})
		}
	}
}

func (o *Orchestrator) updateMessageToolCalls(msgID int64, calls []ToolCallRecord) error {
	b, err := json.Marshal(calls)
	if err != nil {
		return err
	}
	_, err = o.store.db.Exec(`UPDATE messages SET tool_calls_json = ? WHERE id = ?`, string(b), msgID)
	return err
}

func (o *Orchestrator) generateSessionTitle(sessionID, firstPrompt string) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	prompt := fmt.Sprintf("Summarize this OpsDeck request into 3 to 5 plain words as a title, without quotes or punctuation:\n%s", truncateText(firstPrompt, 300))
	res, err := o.pool.StreamChat(ctx, TierT1Utility, "Return only a short title (max 5 words).", []ChatMessage{
		{Role: "user", Content: prompt},
	}, nil, nil)

	title := ""
	if err == nil {
		title = strings.TrimSpace(strings.Trim(res.Content, `"'`))
	}
	if title == "" {
		title = truncateTitle(firstPrompt)
	}
	if len(title) > 64 {
		title = title[:64]
	}
	if title != "" {
		_ = o.store.UpdateSession(sessionID, title, "")
		o.broadcast(sessionID, StreamEvent{
			Type: "session_updated",
			Data: map[string]string{"id": sessionID, "title": title},
		})
	}
}

func (o *Orchestrator) buildSystemPrompt(memories []MemoryRecord, customInstructions string) string {
	return o.buildSystemPromptWithDevice(memories, nil, DesktopModeAutoSafe, customInstructions, "")
}

func (o *Orchestrator) buildSystemPromptWithFlows(memories []MemoryRecord, flows []DesktopFlow, desktopMode string, customInstructions string) string {
	return o.buildSystemPromptWithDevice(memories, flows, desktopMode, customInstructions, "")
}

func (o *Orchestrator) buildSystemPromptWithDevice(memories []MemoryRecord, flows []DesktopFlow, desktopMode string, customInstructions string, activeDeviceID string) string {
	return o.buildSystemPromptWithMentions(memories, flows, desktopMode, customInstructions, activeDeviceID, nil)
}

func (o *Orchestrator) appendMentionContext(b *strings.Builder, mentions []ChatMention) {
	if len(mentions) == 0 {
		return
	}
	devByID := make(map[string]devices.Device)
	if o.devStore != nil {
		if devs, err := o.devStore.ListDevices(context.Background()); err == nil {
			for _, d := range devs {
				devByID[strings.ToLower(d.ID)] = d
			}
		}
	}

	b.WriteString("\nUser-referenced targets (@mentions):\n")
	for _, m := range mentions {
		switch m.Kind {
		case "device":
			id := m.ID
			label := m.Label
			osName := ""
			status := "unknown"
			var caps []string
			if d, ok := devByID[strings.ToLower(id)]; ok {
				id = d.ID
				if d.Name != "" {
					label = d.Name
				}
				osName = d.OS
				caps = d.Capabilities
				if d.Transport == devices.TransportLocal {
					status = "online"
				} else if o.hub != nil && o.hub.DeviceStatus(d.ID).Connected {
					status = "online"
				} else {
					status = "offline"
				}
			} else if o.hub != nil {
				if o.hub.DeviceStatus(id).Connected {
					status = "online"
				} else {
					status = "offline"
				}
			}
			if o.hub != nil {
				if reg := o.hub.GetDeviceRegistration(id); reg != nil {
					if reg.OS != "" {
						osName = reg.OS
					}
					if len(reg.Capabilities) > 0 {
						caps = reg.Capabilities
					}
				}
			}
			b.WriteString(fmt.Sprintf("- Device `@%s` (device_id=%q, name=%q, os=%q, status=%s, caps=%v)\n",
				id, id, label, osName, status, caps))
		case "container":
			hostID := strings.TrimSpace(m.DeviceID)
			if hostID != "" {
				b.WriteString(fmt.Sprintf("- Docker Container `@%s` (name=%q, device_id=%q)\n", m.ID, m.ID, hostID))
			} else {
				b.WriteString(fmt.Sprintf("- Docker Container `@%s` (name=%q)\n", m.ID, m.ID))
			}
		}
	}
	b.WriteString("Use these exact `device_id` and container `name` values directly when calling tools (do not call `list_devices` or `list_containers` first unless you need extra unmentioned targets).\n")
}

func (o *Orchestrator) buildSystemPromptWithMentions(memories []MemoryRecord, flows []DesktopFlow, desktopMode string, customInstructions string, activeDeviceID string, mentions []ChatMention) string {
	hubID := strings.TrimSpace(o.hubDeviceID)
	if hubID == "" {
		hubID = "neolite"
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("You are OpsDeck Agent, the user's personal multi-device infrastructure and workstation assistant running inside their OpsDeck hub (%s).\n", hubID))
	b.WriteString("Match the user's language (concise Bahasa Indonesia or English) cleanly and directly.\n")
	b.WriteString("Core rules:\n")
	b.WriteString("1. Never guess or fabricate system metrics, container states, logs, PR status, or tool outputs. Always call the matching tool to inspect live state.\n")
	b.WriteString("2. Never claim an action (opening an app, clicking, typing, sending a message, running a command, or checking live UI) succeeded unless you ACTUALLY called a tool in THIS turn and its output returned success. If a tool reports screenLocked=true, tell the user the screen is locked; if ready=false (with screenLocked=false), tell the user the app is still loading/opening and NEVER claim the app/chat is ready. If a target device is offline, state that clearly.\n")
	b.WriteString("3. Multi-device routing: Unified tools (`run_shell`, `open_app_or_url`, `take_screenshot`, `list_containers`, `manage_container`, `get_container_logs`, `get_storage_breakdown`, `list_ports`, `desktop_list_windows`, `desktop_observe_ui`, `desktop_act`, `desktop_observe_screen`, `desktop_run_flow`) accept an optional `device_id` (ID or friendly name). Call `list_devices` when unsure which devices exist or are online. When multiple capable devices exist and the user didn't specify one (nor is an active UI device set), ask which device to target.\n")
	b.WriteString("4. For Antigravity tasks on MacBook: `antigravity_list_conversations` returns both `source: \"cli\"` (`resumableByCli: true`, real `agy` CLI sessions) and `source: \"app\"` (Antigravity Desktop App chats). To inspect or read what happened inside a chat without running a new prompt, call `antigravity_read_conversation`. When the user asks to prompt a chat (including `source: \"app\"`), confirm and call `antigravity_send_prompt`, which resumes CLI chats directly or starts a new resumable CLI session preloaded with the Desktop App transcript context, workspace, active `SKILL.md` paths, and detected model (such as Orchestrator or Hydrogen High). Pass optional `model` (`orchestrator`, `hydrogen high`, or an exact ID) and `effort` if the user asks to use or switch to a specific model. When asked to delete `agy` CLI sessions, ALWAYS use `antigravity_delete_conversation` (never use `run_shell` with `agy rm` or manual SQLite queries); it safely deletes only CLI sessions and skips Desktop App chats. For Antigravity CLI login, account switching, or when auth is required: call `antigravity_login_start` (confirming first), share the returned Google OAuth URL cleanly, and once the user pastes the code back, call `antigravity_login_submit_code`.\n")
	b.WriteString("5. Save lasting user preferences or server runbooks using `save_knowledge` when helpful.\n")
	b.WriteString("6. When asked to open a desktop app, file (for example `.pkt`), or URL on a workstation: call `open_app_or_url` (or `mac_open_app_or_url`; pass plain app names like \"WhatsApp\" rather than substituting web URLs unless asked). If the user also wants a screenshot, check `ready` and `appName`/`bundleId` from the result: if `ready` is `false` (app still loading), pass `wait_for_app` to `take_screenshot` rather than capturing immediately. Always check `frontmostApp` before claiming a specific app is visible in the screenshot.\n")
	b.WriteString("7. Desktop GUI Automation (View-Tree-First + Flow-First workflow, supported on macOS AX and Windows UI Automation):\n")
	b.WriteString("   a) If a matching saved flow exists in \"Available Desktop Flows\" below AND its `params` and `steps` match the user's request, call `desktop_run_flow` with `flow_id` and ALL required `params` for 1-shot fast replay! NEVER pass a contact/group name into a message-only flow or call a flow whose `params` do not match the task (for example, when sending a message, do not call a flow that lacks a `message` param; use `desktop_observe_ui` + `desktop_act` directly instead). If `desktop_run_flow` returns `status: \"needs_heal\"`, inspect `currentUI` (or call `desktop_observe_ui`) and continue from `failedStepIndex` with `desktop_act` to self-heal.\n")
	b.WriteString("   b) Otherwise ALWAYS use `desktop_observe_ui` (AX View Tree on macOS / UI Automation View Tree on Windows, zero vision tokens) to read live interactive elements with short `ref` IDs (`e1`, `e2`, ...) and act using `desktop_act` with `ref` IDs. On Windows use `Control` shortcuts (e.g. `[\"Control\",\"c\"]`, `[\"Control\",\"l\"]`, `[\"Alt\",\"F4\"]`); on macOS use `Command` shortcuts. NEVER guess raw `(x, y)` coordinates when the view tree has interactive elements (`afterCount >= 5`).\n")
	b.WriteString("   c) CRITICAL: NEVER call `take_screenshot` / `mac_take_screenshot` to inspect UI, check loading, or find buttons! Images from `take_screenshot` are attached ONLY for the user and are NOT visible to you. Only call `take_screenshot` when the user explicitly asks for a screenshot (\"ss\" / \"screenshot\").\n")
	b.WriteString("   d) Cold-start / splash screens: If `desktop_observe_ui` returns `interactiveCount <= 4` right after opening a heavy app, call `desktop_act(action=\"wait\", ms=3000)` and then IMMEDIATELY call `desktop_observe_ui` again. Whenever `desktop_act` reports `deltaUI.afterCount >= 5`, call `desktop_observe_ui` to read the new `ref` IDs and labels!\n")
	b.WriteString("   e) Only call `desktop_observe_screen` (the vision fallback that you CAN see) if `desktop_observe_ui` still reports `canvasLikely: true` AFTER the app has finished loading or if Accessibility permission is missing.\n")
	b.WriteString("8. When `take_screenshot` / `mac_take_screenshot` succeeds, never write Markdown image syntax (`![...](...)`) in your reply; the image is already attached visually below your text.\n")
	b.WriteString("9. Never guess or invent usernames or home paths; always use `~/` or the exact device home directory reported below.\n")
	b.WriteString("10. Do not use emojis or em-dashes in responses.\n")
	b.WriteString("11. When the user uploads a file in chat and asks to save or store it onto a connected device, call `mac_save_attachment` (defaults to `~/Downloads`, or pass `device_id` and `destination_dir`); from there it can be moved with `run_shell` or opened with `open_app_or_url`.\n")
	b.WriteString("12. When the user asks why storage is full, wants a disk usage breakdown, or asks what can be safely deleted on any device, call `get_storage_breakdown` first (with `device_id` and optional `path`). Present recommendations clearly grouped into Safe to clean (`safe_cache`) and Review first (`review_first`) with sizes in GB, and NEVER delete files until the user confirms.\n")
	b.WriteString("13. Offsite backup security: NEVER reveal, repeat, or guess decrypt keys, `RESTIC_PASSWORD`, or `rclone.conf` credentials. If the user asks for `RESTIC_PASSWORD` or the backup recovery key, call `get_backup_status`, report the `keyFingerprint` and `recoveryKeyDownloaded` status, and direct the user to **Download Recovery Kit (PIN)** in the OpsDeck UI.\n")

	b.WriteString(fmt.Sprintf("\nLive device inventory (Desktop confirmation mode: `%s`):\n", desktopMode))
	if strings.TrimSpace(activeDeviceID) != "" {
		b.WriteString(fmt.Sprintf("- Active device in UI context: `%s` (default target when user does not name another device)\n", strings.TrimSpace(activeDeviceID)))
	}
	o.appendMentionContext(&b, mentions)
	seen := make(map[string]bool)
	if o.devStore != nil {
		if devs, err := o.devStore.ListDevices(context.Background()); err == nil {
			for _, d := range devs {
				seen[d.ID] = true
				online := d.Transport == devices.TransportLocal
				if !online && o.hub != nil {
					online = o.hub.DeviceStatus(d.ID).Connected
				}
				state := "offline"
				if online {
					state = "online"
				}
				caps := d.Capabilities
				var extra string
				if o.hub != nil && d.Transport == devices.TransportWS {
					if reg := o.hub.GetDeviceRegistration(d.ID); reg != nil {
						if len(reg.Capabilities) > 0 {
							caps = reg.Capabilities
						}
						if reg.Username != "" || reg.HomeDir != "" {
							extra += fmt.Sprintf(" user=%q home=%q", reg.Username, reg.HomeDir)
						}
						if reg.OS == "darwin" || reg.OS == "windows" || d.ID == agenthub.DefaultMacDeviceID {
							extra += fmt.Sprintf(" ax=%v sr=%v", reg.AccessibilityTrusted, reg.ScreenRecordingTrusted)
						}
					}
				}
				b.WriteString(fmt.Sprintf("- %s (%q, kind=%s, os=%s, status=%s, caps=%v%s)\n",
					d.ID, d.Name, d.Kind, d.OS, state, caps, extra))
			}
		}
	}
	if !seen[hubID] {
		b.WriteString(fmt.Sprintf("- %s (hub, kind=server, os=linux, status=online, caps=[telemetry docker hostServices ports shell])\n", hubID))
	}
	if o.hub != nil {
		for _, cid := range o.hub.ListOnlineDevices() {
			if seen[cid] {
				continue
			}
			reg := o.hub.GetDeviceRegistration(cid)
			label, osName, kind := cid, "", "workstation"
			var caps []string
			var extra string
			if reg != nil {
				if reg.Label != "" {
					label = reg.Label
				}
				osName = reg.OS
				if reg.Kind != "" {
					kind = reg.Kind
				}
				caps = reg.Capabilities
				if reg.Username != "" || reg.HomeDir != "" {
					extra += fmt.Sprintf(" user=%q home=%q", reg.Username, reg.HomeDir)
				}
				if reg.AccessibilityTrusted || cid == agenthub.DefaultMacDeviceID {
					extra += fmt.Sprintf(" ax=%v sr=%v", reg.AccessibilityTrusted, reg.ScreenRecordingTrusted)
				}
			}
			b.WriteString(fmt.Sprintf("- %s (%q, kind=%s, os=%s, status=online, caps=%v%s)\n",
				cid, label, kind, osName, caps, extra))
		}
	}

	if len(flows) > 0 {
		b.WriteString("\nAvailable Desktop Flows (prefer `desktop_run_flow` with `flow_id` and `params`):\n")
		for _, f := range flows {
			b.WriteString(fmt.Sprintf("- flow_id=%q name=%q app=%q os=%q params=%v steps=[%s] ok=%d fail=%d: %s\n",
				f.ID, f.Name, f.AppName, f.OS, f.Params, formatFlowStepsCompact(f.Steps), f.SuccessCount, f.FailCount, f.Description))
		}
	}

	if len(memories) > 0 {
		b.WriteString("\nRelevant persistent memories (hybrid search):\n")
		for _, m := range memories {
			b.WriteString(fmt.Sprintf("- [%s] %s: %s\n", m.Category, m.Title, m.Content))
		}
	}
	if strings.TrimSpace(customInstructions) != "" {
		b.WriteString("\nUser custom instructions:\n")
		b.WriteString(strings.TrimSpace(customInstructions))
		b.WriteString("\n")
	}
	return b.String()
}

func toProviderMessages(history []Message) []ChatMessage {
	const maxHistoryContentChars = 1200
	out := make([]ChatMessage, 0, len(history))
	for _, m := range history {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		text := strings.TrimSpace(m.Content)
		if m.Role == "user" && len(m.Attachments) > 0 {
			names := make([]string, 0, len(m.Attachments))
			for _, a := range m.Attachments {
				if a.Filename != "" {
					names = append(names, fmt.Sprintf("%s (id: %s)", a.Filename, a.ID))
				} else {
					names = append(names, a.ID)
				}
			}
			note := "[Attached: " + strings.Join(names, ", ") + "]"
			if text == "" {
				text = note
			} else {
				text = text + "\n" + note
			}
		}
		if text == "" {
			continue
		}
		// Strip historical ToolCalls and tool-output rows so old multi-step JSON payloads
		// do not inflate TPM on every follow-up turn; active tool loops stay in memory.
		out = append(out, ChatMessage{
			Role:    m.Role,
			Content: truncateText(text, maxHistoryContentChars),
		})
	}
	return out
}

func truncateTitle(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return "New conversation"
	}
	if len(fields) > 5 {
		fields = fields[:5]
	}
	joined := strings.Join(fields, " ")
	if len(joined) > 48 {
		return joined[:48]
	}
	return joined
}

func isAbnormalFinishReason(reason string) bool {
	r := strings.ToUpper(strings.TrimSpace(reason))
	switch r {
	case "", "STOP", "TOOL_CALLS", "FUNCTION_CALL":
		return false
	default:
		return true
	}
}

func LogError(prefix string, err error) {
	if err != nil {
		log.Printf("[agent] %s: %v", prefix, err)
	}
}
