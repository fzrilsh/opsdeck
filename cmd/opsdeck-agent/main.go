package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"opsdeck/internal/agenthub"
	"opsdeck/internal/config"
	"opsdeck/internal/docker"
	"opsdeck/internal/domain"
)

const telemetryInterval = 10 * time.Second

type ttsJobRequest struct {
	StreamID string
	Seq      int
	Text     string
	IsFinal  bool
}

type agentClient struct {
	rtCfg        AgentRuntimeConfig
	cfg          config.AgentConfig
	dockerClient *docker.Client

	connMu   sync.Mutex
	writeMu  sync.Mutex
	conn     *websocket.Conn
	pushMu   sync.Mutex
	tools    *localToolRunner
	tts      *localTTSEngine
	ttsQueue chan ttsJobRequest
	vnc          *localVNCBridge
	pty          *localPTYManager
	lastVNCState atomic.Int32 // 0=unknown, 1=unavailable, 2=available
}

func (a *agentClient) setConn(c *websocket.Conn) {
	a.connMu.Lock()
	a.conn = c
	a.connMu.Unlock()
}

func (a *agentClient) getConn() *websocket.Conn {
	a.connMu.Lock()
	c := a.conn
	a.connMu.Unlock()
	return c
}

func (a *agentClient) sendRegisterTools(c *websocket.Conn) {
	if a.tools == nil {
		return
	}
	homeDir, _ := os.UserHomeDir()
	username := ""
	if u, err := user.Current(); err == nil && u.Username != "" {
		username = u.Username
	} else if homeDir != "" {
		username = filepath.Base(homeDir)
	}
	ttsReady, ttsSR := a.tts.Status()
	vncReady := a.vnc != nil && a.vnc.IsAvailable()
	vncState := int32(1)
	if vncReady {
		vncState = 2
	}
	a.lastVNCState.Store(vncState)
	axTrusted, srTrusted := desktopPermissionStatus()
	caps := platformCapabilities(a, ttsReady, vncReady)

	if err := a.writeJSON(c, map[string]any{
		"type":                   "register_tools",
		"deviceId":               a.rtCfg.DeviceID,
		"label":                  a.rtCfg.Label,
		"os":                     runtime.GOOS,
		"arch":                   runtime.GOARCH,
		"kind":                   a.rtCfg.Kind,
		"capabilities":           caps,
		"username":               username,
		"homeDir":                homeDir,
		"ttsAvailable":           ttsReady,
		"ttsSampleRate":          ttsSR,
		"vncAvailable":           vncReady,
		"accessibilityTrusted":   axTrusted,
		"screenRecordingTrusted": srTrusted,
		"tools":                  a.tools.toolSpecs(),
	}); err != nil {
		log.Printf("[opsdeck-agent] register_tools failed: %v", err)
	}
}

func (a *agentClient) handleToolCall(ctx context.Context, c *websocket.Conn, reqID, toolName string, rawArgs json.RawMessage) {
	if a.tools == nil {
		_ = a.writeJSON(c, map[string]any{
			"type":  "tool_result",
			"reqId": reqID,
			"ok":    false,
			"error": "local tool runner unavailable",
		})
		return
	}
	content, err := a.tools.Execute(ctx, toolName, rawArgs)
	msg := map[string]any{
		"type":  "tool_result",
		"reqId": reqID,
		"ok":    err == nil,
	}
	if err != nil {
		msg["error"] = err.Error()
	} else {
		msg["content"] = content
	}
	_ = a.writeJSON(c, msg)
}

func (a *agentClient) writeJSON(c *websocket.Conn, payload any) error {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	_ = c.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return c.WriteJSON(payload)
}

func (a *agentClient) writeBinary(c *websocket.Conn, payload []byte) error {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	_ = c.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return c.WriteMessage(websocket.BinaryMessage, payload)
}

func (a *agentClient) ttsWorkerLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case job, ok := <-a.ttsQueue:
			if !ok {
				return
			}
			if a.tts == nil {
				if conn := a.getConn(); conn != nil {
					_ = a.writeJSON(conn, map[string]any{
						"type":     "tts_error",
						"streamId": job.StreamID,
						"error":    "Local Pocket-TTS engine is disabled",
					})
				}
				continue
			}
			err := a.tts.Synthesize(ctx, job.StreamID, job.Seq, job.Text, job.IsFinal, func(flags uint16, pcm []byte) error {
				conn := a.getConn()
				if conn == nil {
					return errors.New("hub connection lost")
				}
				frame := encodeStreamBinaryFrame(job.StreamID, flags, pcm)
				return a.writeBinary(conn, frame)
			})
			if err != nil {
				if !errors.Is(err, context.Canceled) {
					if conn := a.getConn(); conn != nil {
						_ = a.writeJSON(conn, map[string]any{
							"type":     "tts_error",
							"streamId": job.StreamID,
							"error":    err.Error(),
						})
					}
				}
				continue
			}
			if job.IsFinal {
				if conn := a.getConn(); conn != nil {
					_ = a.writeJSON(conn, map[string]any{
						"type":     "tts_end",
						"streamId": job.StreamID,
					})
				}
			}
		}
	}
}

func (a *agentClient) collectAndPush(ctx context.Context, c *websocket.Conn) {
	if !a.pushMu.TryLock() {
		return
	}
	defer a.pushMu.Unlock()

	localHost, localDocker, portList, hostServices := collectPlatformTelemetry(ctx, a)
	payload := map[string]any{
		"type":   "telemetry",
		"host":   localHost,
		"docker": localDocker,
		"ports":  portList,
	}
	if len(hostServices) > 0 {
		payload["hostServices"] = hostServices
	}
	if err := a.writeJSON(c, payload); err != nil {
		log.Printf("[opsdeck-agent] telemetry push failed: %v", err)
		return
	}
	// Re-register capabilities dynamically if local VNC availability changed since last registration.
	curVNC := a.vnc != nil && a.vnc.IsAvailable()
	curState := int32(1)
	if curVNC {
		curState = 2
	}
	if prev := a.lastVNCState.Load(); prev != 0 && prev != curState {
		log.Printf("[opsdeck-agent] local VNC availability changed (%v -> %v); re-registering capabilities", prev == 2, curVNC)
		a.sendRegisterTools(c)
	}
}

func (a *agentClient) handleCommand(ctx context.Context, c *websocket.Conn, reqID, kind, name string, action domain.ContainerAction, tail int) {
	reply := func(ok bool, data any, errMsg string) {
		msg := map[string]any{
			"type":  "cmd_result",
			"reqId": reqID,
			"ok":    ok,
		}
		if data != nil {
			msg["data"] = data
		}
		if errMsg != "" {
			msg["error"] = errMsg
		}
		_ = a.writeJSON(c, msg)
	}

	switch kind {
	case "docker_action":
		if name == "" || action == "" {
			reply(false, nil, "Missing container name or action")
			return
		}
		data, err := handlePlatformDockerCommand(ctx, a, kind, name, action, tail)
		if err != nil {
			reply(false, nil, err.Error())
			return
		}
		a.collectAndPush(ctx, c)
		reply(true, data, "")
	case "docker_logs":
		if name == "" {
			reply(false, nil, "Missing container name")
			return
		}
		data, err := handlePlatformDockerCommand(ctx, a, kind, name, action, tail)
		if err != nil {
			reply(false, nil, err.Error())
			return
		}
		reply(true, data, "")
	case "refresh":
		a.collectAndPush(ctx, c)
		reply(true, map[string]bool{"ok": true}, "")
	default:
		reply(false, nil, "Unsupported agent command")
	}
}

func (a *agentClient) runSession(ctx context.Context) error {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+a.cfg.AgentSecret)
	if a.rtCfg.DeviceID != "" {
		header.Set("X-OpsDeck-Device-ID", a.rtCfg.DeviceID)
	}
	wsURL := buildWSURLWithDeviceID(a.cfg.HubWSURL, a.rtCfg.DeviceID)

	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
		ReadBufferSize:   65536,
		WriteBufferSize:  65536,
	}
	conn, _, err := dialer.DialContext(ctx, wsURL, header)
	if err != nil {
		return err
	}
	defer func() {
		if a.vnc != nil {
			a.vnc.CloseAll()
		}
		if a.pty != nil {
			a.pty.CloseAll()
		}
		_ = conn.Close()
		a.setConn(nil)
	}()

	a.setConn(conn)
	log.Printf("[opsdeck-agent] Connected to %s (deviceId=%s os=%s/%s)", wsURL, a.rtCfg.DeviceID, runtime.GOOS, runtime.GOARCH)
	a.sendRegisterTools(conn)

	_ = conn.SetReadDeadline(time.Now().Add(65 * time.Second))
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(65 * time.Second))
		return nil
	})
	conn.SetPingHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(65 * time.Second))
		a.writeMu.Lock()
		err := conn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(5*time.Second))
		a.writeMu.Unlock()
		return err
	})

	sessionCtx, cancelSession := context.WithCancel(ctx)
	defer cancelSession()

	go a.collectAndPush(sessionCtx, conn)

	go func() {
		telTicker := time.NewTicker(telemetryInterval)
		pingTicker := time.NewTicker(25 * time.Second)
		defer telTicker.Stop()
		defer pingTicker.Stop()
		for {
			select {
			case <-sessionCtx.Done():
				return
			case <-telTicker.C:
				a.collectAndPush(sessionCtx, conn)
			case <-pingTicker.C:
				a.writeMu.Lock()
				err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
				a.writeMu.Unlock()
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
			return err
		}
		_ = conn.SetReadDeadline(time.Now().Add(65 * time.Second))

		if msgType == websocket.BinaryMessage {
			if sid, flags, payload, ok := decodeStreamBinaryFrame(raw); ok {
				if (flags&agenthub.FrameFlagVNCData) != 0 && a.vnc != nil {
					a.vnc.Write(sid, payload)
				}
				if (flags&FrameFlagPTYData) != 0 && a.pty != nil {
					a.pty.Write(sid, payload)
				}
			}
			continue
		}

		var msg struct {
			Type     string                 `json:"type"`
			ReqID    string                 `json:"reqId"`
			Kind     string                 `json:"kind"`
			Name     string                 `json:"name"`
			Action   domain.ContainerAction `json:"action"`
			Tail     int                    `json:"tail"`
			ToolName string                 `json:"toolName"`
			Args     json.RawMessage        `json:"args"`
			StreamID string                 `json:"streamId"`
			Seq      int                    `json:"seq"`
			Text     string                 `json:"text"`
			IsFinal  bool                   `json:"isFinal"`
			Cols     int                    `json:"cols"`
			Rows     int                    `json:"rows"`
			Shell    string                 `json:"shell"`
			Reason   string                 `json:"reason"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			log.Printf("[opsdeck-agent] bad command message: %v", err)
			continue
		}
		switch {
		case msg.Type == "cmd" && msg.ReqID != "" && msg.Kind != "":
			go a.handleCommand(sessionCtx, conn, msg.ReqID, msg.Kind, msg.Name, msg.Action, msg.Tail)
		case msg.Type == "tool_call" && msg.ReqID != "" && msg.ToolName != "":
			go a.handleToolCall(sessionCtx, conn, msg.ReqID, msg.ToolName, msg.Args)
		case msg.Type == "tts_request" && msg.StreamID != "":
			select {
			case a.ttsQueue <- ttsJobRequest{StreamID: msg.StreamID, Seq: msg.Seq, Text: msg.Text, IsFinal: msg.IsFinal}:
			default:
				_ = a.writeJSON(conn, map[string]any{
					"type":     "tts_error",
					"streamId": msg.StreamID,
					"error":    "Local TTS queue full",
				})
			}
		case msg.Type == "tts_cancel" && msg.StreamID != "":
			if a.tts != nil {
				a.tts.Cancel(msg.StreamID)
			}
		case msg.Type == "vnc_open" && msg.StreamID != "":
			if a.vnc != nil {
				sid := msg.StreamID
				go a.vnc.Open(
					sid,
					func(flags uint16, payload []byte) error {
						return a.writeBinary(conn, encodeStreamBinaryFrame(sid, flags, payload))
					},
					func(payload map[string]any) error {
						return a.writeJSON(conn, payload)
					},
				)
			}
		case msg.Type == "vnc_close" && msg.StreamID != "":
			if a.vnc != nil {
				a.vnc.Close(msg.StreamID)
			}
		case msg.Type == "pty_open" && msg.StreamID != "":
			if a.pty != nil {
				sid := msg.StreamID
				cols, rows, shell := msg.Cols, msg.Rows, msg.Shell
				go a.pty.Open(
					sid,
					cols,
					rows,
					shell,
					func(flags uint16, payload []byte) error {
						return a.writeBinary(conn, encodeStreamBinaryFrame(sid, flags, payload))
					},
					func(payload map[string]any) error {
						return a.writeJSON(conn, payload)
					},
				)
			}
		case msg.Type == "pty_resize" && msg.StreamID != "":
			if a.pty != nil {
				a.pty.Resize(msg.StreamID, msg.Cols, msg.Rows)
			}
		case msg.Type == "pty_close" && msg.StreamID != "":
			if a.pty != nil {
				a.pty.Close(msg.StreamID, msg.Reason)
			}
		}
	}
}

func parseCLIFlags() cliOptions {
	var opts cliOptions
	flag.StringVar(&opts.EnrollURL, "enroll", "", "Hub base URL to enroll with (e.g. https://opsdeck.example.com)")
	flag.StringVar(&opts.Token, "token", "", "One-time enrollment token")
	flag.StringVar(&opts.DeviceID, "device-id", "", "Explicit device ID override")
	flag.StringVar(&opts.Label, "label", "", "Explicit device display label")
	flag.StringVar(&opts.Kind, "kind", "", "Device kind: workstation or server")
	flag.StringVar(&opts.ConfigPath, "config", "", "Path to persistent agent config JSON")
	flag.BoolVar(&opts.Run, "run", false, "Continue running agent after --enroll completes")
	flag.Parse()
	return opts
}

func main() {
	opts := parseCLIFlags()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if opts.EnrollURL != "" || opts.Token != "" {
		enrolled, cfgPath, err := runEnrollment(ctx, opts)
		if err != nil {
			log.Fatalf("[opsdeck-agent] enrollment failed: %v", err)
		}
		log.Printf("[opsdeck-agent] Enrolled deviceId=%q label=%q kind=%q hubWsUrl=%s (saved to %s)",
			enrolled.DeviceID, enrolled.Label, enrolled.Kind, enrolled.HubWSURL, cfgPath)
		if !opts.Run {
			return
		}
	}

	rtCfg, err := loadRuntimeConfig(opts)
	if err != nil {
		log.Fatalf("[opsdeck-agent] config error: %v", err)
	}
	if rtCfg.AgentSecret == "" {
		log.Fatal("[opsdeck-agent] agent token/secret is missing (enroll with --enroll/--token or set OPSDECK_AGENT_SECRET in .env.agent)")
	}

	agent := &agentClient{
		rtCfg:        rtCfg,
		cfg:          rtCfg.AgentConfig,
		dockerClient: docker.NewClient(rtCfg.DockerHost),
		ttsQueue:     make(chan ttsJobRequest, 32),
		vnc:          newLocalVNCBridge(rtCfg.VNCAddr),
		pty:          newLocalPTYManager(),
	}
	if rtCfg.TTSEnabled {
		agent.tts = newLocalTTSEngine(rtCfg.UVBin, rtCfg.TTSConfig, rtCfg.TTSVoice, rtCfg.TTSSteps)
		defer agent.tts.Shutdown()
		go agent.ttsWorkerLoop(ctx)
		agent.tts.StartAsync(ctx, func(_ int) {
			if c := agent.getConn(); c != nil {
				agent.sendRegisterTools(c)
			}
		})
	}
	agent.tools = newLocalToolRunner(func(ev agenthub.JobEvent) {
		conn := agent.getConn()
		if conn == nil {
			return
		}
		if err := agent.writeJSON(conn, map[string]any{
			"type":           "job_event",
			"jobId":          ev.JobID,
			"sessionId":      ev.SessionID,
			"deviceId":       ev.DeviceID,
			"status":         ev.Status,
			"title":          ev.Title,
			"conversationId": ev.ConversationID,
			"summary":        ev.Summary,
			"output":         ev.Output,
			"error":          ev.Error,
			"timestamp":      ev.Timestamp,
		}); err != nil {
			log.Printf("[opsdeck-agent] job_event send failed: %v", err)
		}
	})
	agent.tools.deviceID = rtCfg.DeviceID
	agent.tools.dockerClient = agent.dockerClient

	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		started := time.Now()
		err := agent.runSession(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > 30*time.Second {
			backoff = 2 * time.Second
		}
		log.Printf("[opsdeck-agent] Disconnected (%v), reconnecting in %s", err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30*time.Second
		}
	}
}
