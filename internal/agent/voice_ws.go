package agent

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gorilla/websocket"
	"opsdeck/internal/agenthub"
)

const voiceFlagFinal uint16 = 0x0002

var voiceWSUpgrader = websocket.Upgrader{
	ReadBufferSize:  8192,
	WriteBufferSize: 32768,
	CheckOrigin:     func(_ *http.Request) bool { return true },
}

func newVoiceStreamID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func encodeVoiceBinaryFrame(streamID string, flags uint16, pcm []byte) []byte {
	out := make([]byte, 18+len(pcm))
	n := len(streamID)
	if n > 16 {
		n = 16
	}
	copy(out[:16], streamID[:n])
	binary.BigEndian.PutUint16(out[16:18], flags)
	copy(out[18:], pcm)
	return out
}

func (h *Handler) handleVoiceWS(w http.ResponseWriter, r *http.Request) {
	conn, err := voiceWSUpgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[agent-voice] ws upgrade error: %v", err)
		return
	}
	defer conn.Close()
	conn.SetReadLimit(5 << 20)

	var (
		writeMu sync.Mutex
		stateMu sync.Mutex

		sessionID      string
		tier           = "fast"
		activeCancel   context.CancelFunc
		activeStreamID string
	)

	writeJSONFrame := func(payload map[string]any) {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_ = conn.WriteJSON(payload)
	}

	writeBinaryFrame := func(frame []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteMessage(websocket.BinaryMessage, frame)
	}

	cancelActiveTurn := func(reasonState string) {
		stateMu.Lock()
		cancelFn := activeCancel
		sid := activeStreamID
		activeCancel = nil
		activeStreamID = ""
		stateMu.Unlock()

		if cancelFn != nil {
			cancelFn()
		}
		if sid != "" {
			_ = h.hub.SendTTSCancel(sid)
		}
		if reasonState != "" {
			writeJSONFrame(map[string]any{"type": "state", "state": reasonState})
		}
	}

	ttsAvail, ttsSR := h.hub.TTSStatus()
	writeJSONFrame(map[string]any{
		"type":          "ready",
		"ttsAvailable":  ttsAvail,
		"ttsSampleRate": ttsSR,
	})

	defer cancelActiveTurn("")

	connCtx, cancelConn := context.WithCancel(r.Context())
	defer cancelConn()

	for {
		msgType, raw, err := conn.ReadMessage()
		if err != nil {
			break
		}

		if msgType == websocket.TextMessage {
			var ctrl struct {
				Type      string `json:"type"`
				SessionID string `json:"sessionId"`
				Tier      string `json:"tier"`
			}
			if jerr := json.Unmarshal(raw, &ctrl); jerr != nil {
				continue
			}
			switch ctrl.Type {
			case "start":
				sid := strings.TrimSpace(ctrl.SessionID)
				t := strings.TrimSpace(ctrl.Tier)
				if t != "deep" {
					t = "fast"
				}
				if sid == "" {
					if created, cerr := h.store.CreateSession("Voice conversation", "voice", t); cerr == nil {
						sid = created.ID
					}
				} else if _, gerr := h.store.GetSession(sid); gerr != nil {
					if created, cerr := h.store.CreateSession("Voice conversation", "voice", t); cerr == nil {
						sid = created.ID
					}
				}
				stateMu.Lock()
				sessionID = sid
				tier = t
				stateMu.Unlock()

				avail, sr := h.hub.TTSStatus()
				writeJSONFrame(map[string]any{
					"type":          "session",
					"sessionId":     sid,
					"tier":          t,
					"state":         "listening",
					"ttsAvailable":  avail,
					"ttsSampleRate": sr,
				})
			case "barge_in":
				cancelActiveTurn("listening")
			case "end":
				cancelActiveTurn("")
				return
			}
			continue
		}

		if msgType != websocket.BinaryMessage || len(raw) == 0 {
			continue
		}

		audioCopy := make([]byte, len(raw))
		copy(audioCopy, raw)

		cancelActiveTurn("")

		turnCtx, turnCancel := context.WithCancel(connCtx)
		stateMu.Lock()
		activeCancel = turnCancel
		curSessID := sessionID
		curTier := tier
		stateMu.Unlock()

		go func(ctx context.Context, cancel context.CancelFunc, wav []byte, sid, tierVal string) {
			defer cancel()

			writeJSONFrame(map[string]any{"type": "state", "state": "transcribing"})

			transcript, sttErr := h.pool.TranscribeAudio(ctx, wav, "speech.wav", "audio/wav")
			if ctx.Err() != nil {
				return
			}
			if sttErr != nil {
				writeJSONFrame(map[string]any{"type": "error", "error": sttErr.Error()})
				writeJSONFrame(map[string]any{"type": "state", "state": "listening"})
				return
			}
			transcript = strings.TrimSpace(transcript)
			if transcript == "" || isLikelySTTHallucination(transcript) {
				writeJSONFrame(map[string]any{"type": "state", "state": "listening"})
				return
			}

			if sid == "" {
				if created, cerr := h.store.CreateSession("Voice conversation", "voice", tierVal); cerr == nil {
					sid = created.ID
					stateMu.Lock()
					sessionID = sid
					stateMu.Unlock()
					writeJSONFrame(map[string]any{"type": "session", "sessionId": sid, "tier": tierVal})
				}
			}

			writeJSONFrame(map[string]any{"type": "transcript", "text": transcript})
			writeJSONFrame(map[string]any{"type": "state", "state": "thinking"})

			avail, sr := h.hub.TTSStatus()
			var (
				streamOnce sync.Once
				streamID   string
				unsubTTS   func()
				ttsCh      <-chan agenthub.TTSChunkEvent
				relayDone  chan struct{}
			)

			startRelayIfNeeded := func() {
				if !avail || streamID != "" {
					return
				}
				streamID = newVoiceStreamID()
				ttsCh, unsubTTS = h.hub.SubscribeTTS(streamID)
				relayDone = make(chan struct{})

				stateMu.Lock()
				if ctx.Err() == nil {
					activeStreamID = streamID
				}
				stateMu.Unlock()

				writeJSONFrame(map[string]any{
					"type":       "state",
					"state":      "speaking",
					"streamId":   streamID,
					"sampleRate": sr,
				})

				go func(myStreamID string, ch <-chan agenthub.TTSChunkEvent, doneSignal chan struct{}) {
					defer close(doneSignal)
					if unsubTTS != nil {
						defer unsubTTS()
					}
					for {
						select {
						case <-ctx.Done():
							return
						case ev, ok := <-ch:
							if !ok {
								return
							}
							if ev.Err != "" {
								writeJSONFrame(map[string]any{"type": "tts_error", "streamId": myStreamID, "error": ev.Err})
								return
							}
							if len(ev.PCM) > 0 {
								if werr := writeBinaryFrame(encodeVoiceBinaryFrame(myStreamID, ev.Flags, ev.PCM)); werr != nil {
									return
								}
							}
							if ev.Done || (ev.Flags&voiceFlagFinal) != 0 {
								writeJSONFrame(map[string]any{"type": "tts_done", "streamId": myStreamID})
								return
							}
						}
					}
				}(streamID, ttsCh, relayDone)
			}

			_, turnErr := h.orchestrator.RunVoiceTurn(
				ctx,
				sid,
				transcript,
				tierVal,
				func(ev StreamEvent) {
					writeJSONFrame(map[string]any{
						"type": ev.Type,
						"data": ev.Data,
					})
				},
				func(seq int, sentence string, isFinal bool) {
					if ctx.Err() != nil {
						return
					}
					if !avail {
						writeJSONFrame(map[string]any{
							"type":    "tts_unavailable",
							"text":    sentence,
							"isFinal": isFinal,
						})
						return
					}
					streamOnce.Do(startRelayIfNeeded)
					if streamID == "" {
						return
					}
					if serr := h.hub.SendTTSRequest(streamID, seq, sentence, isFinal); serr != nil {
						writeJSONFrame(map[string]any{"type": "tts_error", "streamId": streamID, "error": serr.Error()})
					}
				},
			)

			if relayDone != nil {
				select {
				case <-relayDone:
				case <-ctx.Done():
				case <-time.After(30 * time.Second):
				}
			}

			stateMu.Lock()
			if activeStreamID == streamID {
				activeStreamID = ""
			}
			activeCancel = nil
			stateMu.Unlock()

			if ctx.Err() == nil {
				if turnErr != nil {
					writeJSONFrame(map[string]any{"type": "error", "error": turnErr.Error()})
				}
				writeJSONFrame(map[string]any{"type": "state", "state": "listening"})
			}
		}(turnCtx, turnCancel, audioCopy, curSessID, curTier)
	}
}

func isLikelySTTHallucination(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return true
	}
	hasAlphaNum := false
	for _, r := range trimmed {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			hasAlphaNum = true
			break
		}
	}
	if !hasAlphaNum {
		return true
	}
	lower := strings.ToLower(trimmed)
	for _, phrase := range []string{
		"terima kasih telah menonton",
		"terima kasih sudah menonton",
		"jangan lupa subscribe",
		"subtitles by",
		"amara.org",
		"thanks for watching",
	} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}
