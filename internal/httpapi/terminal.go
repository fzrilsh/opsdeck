package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
)

var terminalWSUpgrader = websocket.Upgrader{
	ReadBufferSize:  8192,
	WriteBufferSize: 16384,
	CheckOrigin:     func(_ *http.Request) bool { return true },
}

func clampTermSize(cols, rows int) (int, int) {
	if cols <= 0 {
		cols = 100
	} else if cols < 20 {
		cols = 20
	} else if cols > 400 {
		cols = 400
	}
	if rows <= 0 {
		rows = 30
	} else if rows < 5 {
		rows = 5
	} else if rows > 120 {
		rows = 120
	}
	return cols, rows
}

func (s *Server) sshTargetStrings() (user, connectHost, displayHost string, port int) {
	user = strings.TrimSpace(s.cfg.SSHUser)
	if user == "" {
		user = "deploy"
	}
	displayHost = strings.TrimSpace(s.cfg.SSHHost)
	connectHost = strings.TrimSpace(s.cfg.SSHConnectHost)
	if connectHost == "" {
		connectHost = displayHost
	}
	if displayHost == "" {
		displayHost = connectHost
	}
	port = s.cfg.SSHPort
	if port <= 0 {
		port = 2222
	}
	return user, connectHost, displayHost, port
}

func (s *Server) sshSignerFromConfig() (ssh.Signer, string) {
	keyPath := strings.TrimSpace(s.cfg.SSHKeyPath)
	if keyPath == "" {
		return nil, "SSH_KEY_PATH is not configured"
	}
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Sprintf("SSH key unavailable at %s (%v)", keyPath, err)
	}
	signer, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		return nil, fmt.Sprintf("Failed to parse SSH private key (%v)", err)
	}
	return signer, ""
}

func (s *Server) handleRemoteTerminalStatus(w http.ResponseWriter, _ *http.Request) {
	user, _, displayHost, port := s.sshTargetStrings()
	signer, reason := s.sshSignerFromConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"available": signer != nil,
		"transport": "ssh",
		"os":        "linux",
		"user":      user,
		"host":      displayHost,
		"port":      port,
		"reason":    reason,
	})
}

func (s *Server) handleRemoteTerminalWS(w http.ResponseWriter, r *http.Request) {
	conn, err := terminalWSUpgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[ssh-term] ws upgrade error: %v", err)
		return
	}
	defer conn.Close()
	conn.SetReadLimit(1 << 20)

	var wsMu sync.Mutex
	writeJSONMsg := func(payload map[string]any) {
		wsMu.Lock()
		defer wsMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_ = conn.WriteJSON(payload)
	}
	writeBinaryMsg := func(data []byte) error {
		wsMu.Lock()
		defer wsMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteMessage(websocket.BinaryMessage, data)
	}

	user, connectHost, displayHost, port := s.sshTargetStrings()
	signer, reason := s.sshSignerFromConfig()
	if signer == nil {
		writeJSONMsg(map[string]any{"type": "error", "message": reason})
		return
	}

	colsParam, _ := strconv.Atoi(r.URL.Query().Get("cols"))
	rowsParam, _ := strconv.Atoi(r.URL.Query().Get("rows"))
	cols, rows := clampTermSize(colsParam, rowsParam)

	sshCfg := &ssh.ClientConfig{
		User:            user,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         10 * time.Second,
	}

	addr := net.JoinHostPort(connectHost, strconv.Itoa(port))
	sshClient, err := ssh.Dial("tcp", addr, sshCfg)
	if err != nil {
		writeJSONMsg(map[string]any{
			"type":    "error",
			"message": fmt.Sprintf("SSH dial to %s@%s:%d failed: %v", user, displayHost, port, err),
		})
		return
	}
	defer sshClient.Close()

	session, err := sshClient.NewSession()
	if err != nil {
		writeJSONMsg(map[string]any{"type": "error", "message": fmt.Sprintf("Failed to open SSH session: %v", err)})
		return
	}
	defer session.Close()

	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	if err := session.RequestPty("xterm-256color", rows, cols, modes); err != nil {
		writeJSONMsg(map[string]any{"type": "error", "message": fmt.Sprintf("PTY allocation failed: %v", err)})
		return
	}

	stdinPipe, err := session.StdinPipe()
	if err != nil {
		writeJSONMsg(map[string]any{"type": "error", "message": fmt.Sprintf("SSH stdin error: %v", err)})
		return
	}
	stdoutPipe, err := session.StdoutPipe()
	if err != nil {
		writeJSONMsg(map[string]any{"type": "error", "message": fmt.Sprintf("SSH stdout error: %v", err)})
		return
	}
	stderrPipe, err := session.StderrPipe()
	if err != nil {
		writeJSONMsg(map[string]any{"type": "error", "message": fmt.Sprintf("SSH stderr error: %v", err)})
		return
	}

	if err := session.Shell(); err != nil {
		writeJSONMsg(map[string]any{"type": "error", "message": fmt.Sprintf("Failed to start shell: %v", err)})
		return
	}

	writeJSONMsg(map[string]any{
		"type":   "ready",
		"target": fmt.Sprintf("%s@%s:%d", user, displayHost, port),
		"cols":   cols,
		"rows":   rows,
	})

	doneCh := make(chan struct{})
	var closeOnce sync.Once
	signalDone := func() {
		closeOnce.Do(func() { close(doneCh) })
	}
	defer signalDone()

	var ioWG sync.WaitGroup
	streamReader := func(src io.Reader) {
		defer ioWG.Done()
		buf := make([]byte, 8192)
		for {
			n, rerr := src.Read(buf)
			if n > 0 {
				chunk := make([]byte, n)
				copy(chunk, buf[:n])
				if werr := writeBinaryMsg(chunk); werr != nil {
					return
				}
			}
			if rerr != nil {
				return
			}
		}
	}
	ioWG.Add(2)
	go streamReader(stdoutPipe)
	go streamReader(stderrPipe)

	// Wait for remote shell exit in background.
	go func() {
		waitErr := session.Wait()
		ioDone := make(chan struct{})
		go func() {
			ioWG.Wait()
			close(ioDone)
		}()
		select {
		case <-ioDone:
		case <-time.After(500 * time.Millisecond):
		}

		exitCode := 0
		if waitErr != nil {
			var exitErr *ssh.ExitError
			if errors.As(waitErr, &exitErr) {
				exitCode = exitErr.ExitStatus()
			}
		}
		writeJSONMsg(map[string]any{"type": "exit", "code": exitCode})
		signalDone()
		_ = conn.Close()
	}()

	// Keep WebSocket alive across Cloudflare Tunnel while shell is idle.
	_ = conn.SetReadDeadline(time.Now().Add(70 * time.Second))
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(70 * time.Second))
		return nil
	})
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-doneCh:
				return
			case <-ticker.C:
				wsMu.Lock()
				_ = conn.SetWriteDeadline(time.Now().Add(8 * time.Second))
				perr := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
				wsMu.Unlock()
				if perr != nil {
					return
				}
			}
		}
	}()

	for {
		msgType, raw, rerr := conn.ReadMessage()
		if rerr != nil {
			break
		}
		_ = conn.SetReadDeadline(time.Now().Add(70 * time.Second))

		if msgType == websocket.BinaryMessage {
			if len(raw) > 0 {
				if _, werr := stdinPipe.Write(raw); werr != nil {
					break
				}
			}
			continue
		}
		if msgType != websocket.TextMessage {
			continue
		}

		var ctrl struct {
			Type string `json:"type"`
			Data string `json:"data"`
			Cols int    `json:"cols"`
			Rows int    `json:"rows"`
		}
		if jerr := json.Unmarshal(raw, &ctrl); jerr != nil {
			continue
		}
		switch ctrl.Type {
		case "input":
			if ctrl.Data != "" {
				if _, werr := io.WriteString(stdinPipe, ctrl.Data); werr != nil {
					return
				}
			}
		case "resize":
			nc, nr := clampTermSize(ctrl.Cols, ctrl.Rows)
			_ = session.WindowChange(nr, nc)
		case "ping":
			writeJSONMsg(map[string]any{"type": "pong"})
		}
	}
}

func (s *Server) serveDevicePTYStatus(w http.ResponseWriter, deviceID string) {
	if s.hub == nil || !s.hub.DeviceStatus(deviceID).Connected {
		writeJSON(w, http.StatusOK, map[string]any{
			"available": false,
			"deviceId":  deviceID,
			"transport": "pty",
			"reason":    fmt.Sprintf("Device %q is currently offline.", deviceID),
		})
		return
	}
	reg := s.hub.GetDeviceRegistration(deviceID)
	osName := ""
	hasTerminal := true
	if reg != nil {
		osName = reg.OS
		if len(reg.Capabilities) > 0 {
			hasTerminal = false
			for _, c := range reg.Capabilities {
				if strings.EqualFold(c, "terminal") {
					hasTerminal = true
					break
				}
			}
		}
	}
	reason := ""
	if !hasTerminal {
		reason = fmt.Sprintf("Device %q does not advertise terminal capability.", deviceID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"available": hasTerminal,
		"deviceId":  deviceID,
		"transport": "pty",
		"os":        osName,
		"reason":    reason,
	})
}

func (s *Server) serveDevicePTYWS(w http.ResponseWriter, r *http.Request, deviceID string) {
	conn, err := terminalWSUpgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[pty-term] ws upgrade error (%s): %v", deviceID, err)
		return
	}
	defer conn.Close()
	conn.SetReadLimit(1 << 20)

	var wsMu sync.Mutex
	writeJSONMsg := func(payload map[string]any) {
		wsMu.Lock()
		defer wsMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_ = conn.WriteJSON(payload)
	}
	writeBinaryMsg := func(data []byte) error {
		wsMu.Lock()
		defer wsMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteMessage(websocket.BinaryMessage, data)
	}

	if s.hub == nil || !s.hub.DeviceStatus(deviceID).Connected {
		writeJSONMsg(map[string]any{"type": "error", "message": fmt.Sprintf("Device %q is currently offline.", deviceID)})
		return
	}

	colsParam, _ := strconv.Atoi(r.URL.Query().Get("cols"))
	rowsParam, _ := strconv.Atoi(r.URL.Query().Get("rows"))
	cols, rows := clampTermSize(colsParam, rowsParam)
	shell := strings.TrimSpace(r.URL.Query().Get("shell"))

	streamID := newVNCStreamID()
	evCh := s.hub.SubscribePTY(streamID)
	defer s.hub.UnsubscribePTY(streamID)

	if err := s.hub.OpenPTY(deviceID, streamID, cols, rows, shell); err != nil {
		writeJSONMsg(map[string]any{"type": "error", "message": err.Error()})
		return
	}
	defer func() {
		_ = s.hub.ClosePTY(deviceID, streamID, "ws_closed")
	}()

	doneCh := make(chan struct{})
	var closeOnce sync.Once
	signalDone := func() {
		closeOnce.Do(func() { close(doneCh) })
	}
	defer signalDone()

	go func() {
		defer signalDone()
		for {
			select {
			case <-doneCh:
				return
			case ev, ok := <-evCh:
				if !ok {
					return
				}
				if ev.Ready {
					readyCols := ev.Cols
					if readyCols <= 0 {
						readyCols = cols
					}
					readyRows := ev.Rows
					if readyRows <= 0 {
						readyRows = rows
					}
					writeJSONMsg(map[string]any{
						"type":   "ready",
						"target": deviceID,
						"shell":  ev.Shell,
						"cols":   readyCols,
						"rows":   readyRows,
					})
				}
				if len(ev.Data) > 0 {
					if werr := writeBinaryMsg(ev.Data); werr != nil {
						_ = conn.Close()
						return
					}
				}
				if ev.Err != "" {
					writeJSONMsg(map[string]any{"type": "error", "message": ev.Err})
				}
				if ev.Closed {
					writeJSONMsg(map[string]any{"type": "exit", "code": 0, "reason": ev.Reason})
					_ = conn.Close()
					return
				}
			}
		}
	}()

	_ = conn.SetReadDeadline(time.Now().Add(70 * time.Second))
	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(70 * time.Second))
		return nil
	})
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-doneCh:
				return
			case <-ticker.C:
				wsMu.Lock()
				_ = conn.SetWriteDeadline(time.Now().Add(8 * time.Second))
				perr := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
				wsMu.Unlock()
				if perr != nil {
					return
				}
			}
		}
	}()

	for {
		msgType, raw, rerr := conn.ReadMessage()
		if rerr != nil {
			break
		}
		_ = conn.SetReadDeadline(time.Now().Add(70 * time.Second))

		if msgType == websocket.BinaryMessage {
			if len(raw) > 0 {
				if werr := s.hub.SendPTYInput(deviceID, streamID, raw); werr != nil {
					break
				}
			}
			continue
		}
		if msgType != websocket.TextMessage {
			continue
		}

		var ctrl struct {
			Type string `json:"type"`
			Data string `json:"data"`
			Cols int    `json:"cols"`
			Rows int    `json:"rows"`
		}
		if jerr := json.Unmarshal(raw, &ctrl); jerr != nil {
			continue
		}
		switch ctrl.Type {
		case "input":
			if ctrl.Data != "" {
				if werr := s.hub.SendPTYInput(deviceID, streamID, []byte(ctrl.Data)); werr != nil {
					return
				}
			}
		case "resize":
			nc, nr := clampTermSize(ctrl.Cols, ctrl.Rows)
			_ = s.hub.ResizePTY(deviceID, streamID, nc, nr)
		case "ping":
			writeJSONMsg(map[string]any{"type": "pong"})
		}
	}
}
