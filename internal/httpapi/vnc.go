package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"opsdeck/internal/agenthub"
)

var vncWSUpgrader = websocket.Upgrader{
	ReadBufferSize:  65536,
	WriteBufferSize: 65536,
	Subprotocols:    []string{"binary"},
	CheckOrigin:     func(_ *http.Request) bool { return true },
}

func newVNCStreamID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) writeDeviceVNCStatus(w http.ResponseWriter, deviceID string) {
	if s.hub == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"deviceId":     deviceID,
			"available":    false,
			"connected":    false,
			"macConnected": false,
			"vncAvailable": false,
			"reason":       "Agent hub is unavailable.",
		})
		return
	}
	connected, vncAvail := s.hub.VNCStatusForDevice(deviceID)
	reason := ""
	if !connected {
		reason = fmt.Sprintf("Device %q is currently offline.", deviceID)
		if deviceID == agenthub.DefaultMacDeviceID {
			reason = "MacBook agent is currently offline."
		}
	} else if !vncAvail {
		reason = "VNC / Screen Sharing (port 5900) was not reachable from opsdeck-agent."
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deviceId":     deviceID,
		"available":    vncAvail,
		"connected":    connected,
		"macConnected": connected,
		"vncAvailable": vncAvail,
		"reason":       reason,
	})
}

func (s *Server) handleLocalVNCStatus(w http.ResponseWriter, _ *http.Request) {
	s.writeDeviceVNCStatus(w, agenthub.DefaultMacDeviceID)
}

func (s *Server) handleLocalVNCWS(w http.ResponseWriter, r *http.Request) {
	s.serveDeviceVNCWS(w, r, agenthub.DefaultMacDeviceID)
}

func (s *Server) serveDeviceVNCWS(w http.ResponseWriter, r *http.Request, deviceID string) {
	conn, err := vncWSUpgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[vnc-bridge] ws upgrade error (%s): %v", deviceID, err)
		return
	}
	defer conn.Close()
	conn.SetReadLimit(4 << 20)

	var wsMu sync.Mutex
	closeWithReason := func(code int, reason string) {
		wsMu.Lock()
		_ = conn.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(code, reason),
			time.Now().Add(2*time.Second),
		)
		wsMu.Unlock()
		_ = conn.Close()
	}

	if s.hub == nil || !s.hub.DeviceStatus(deviceID).Connected {
		closeWithReason(websocket.CloseTryAgainLater, fmt.Sprintf("Device %q is offline", deviceID))
		return
	}

	streamID := newVNCStreamID()
	evCh, unsub, err := s.hub.OpenVNCForDevice(deviceID, streamID)
	if err != nil {
		closeWithReason(websocket.CloseTryAgainLater, err.Error())
		return
	}
	defer func() {
		unsub()
		_ = s.hub.CloseVNCForDevice(deviceID, streamID)
	}()

	doneCh := make(chan struct{})
	var closeOnce sync.Once
	signalDone := func() {
		closeOnce.Do(func() { close(doneCh) })
	}
	defer signalDone()

	// Forward RFB bytes from device agent to browser WebSocket.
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
				if len(ev.Data) > 0 {
					wsMu.Lock()
					_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
					werr := conn.WriteMessage(websocket.BinaryMessage, ev.Data)
					wsMu.Unlock()
					if werr != nil {
						_ = conn.Close()
						return
					}
				}
				if ev.Closed {
					reason := ev.Err
					if reason == "" {
						reason = "VNC stream closed"
					}
					closeWithReason(websocket.CloseNormalClosure, reason)
					return
				}
			}
		}
	}()

	// Keep WebSocket alive across Cloudflare Tunnel during idle screen viewing.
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
					_ = conn.Close()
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
		if msgType != websocket.BinaryMessage || len(raw) == 0 {
			continue
		}
		if serr := s.hub.SendVNCDataForDevice(deviceID, streamID, raw); serr != nil {
			break
		}
	}
}
