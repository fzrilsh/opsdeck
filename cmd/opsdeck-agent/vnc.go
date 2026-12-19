package main

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/agenthub"
)

type localVNCBridge struct {
	addr string

	mu       sync.Mutex
	sessions map[string]net.Conn
}

func newLocalVNCBridge(addr string) *localVNCBridge {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		trimmed = "127.0.0.1:5900"
	}
	return &localVNCBridge{
		addr:     trimmed,
		sessions: make(map[string]net.Conn),
	}
}

func (b *localVNCBridge) IsAvailable() bool {
	if b == nil {
		return false
	}
	conn, err := net.DialTimeout("tcp", b.addr, 1*time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (b *localVNCBridge) Open(
	streamID string,
	sendBinary func(flags uint16, payload []byte) error,
	sendJSON func(map[string]any) error,
) {
	if b == nil || streamID == "" {
		return
	}
	conn, err := net.DialTimeout("tcp", b.addr, 5*time.Second)
	if err != nil {
		_ = sendJSON(map[string]any{
			"type":     "vnc_error",
			"streamId": streamID,
			"error":    fmt.Sprintf("Unable to reach local VNC / Screen Sharing on %s (%v). Ensure VNC server is running.", b.addr, err),
		})
		return
	}

	b.mu.Lock()
	if old, ok := b.sessions[streamID]; ok {
		_ = old.Close()
	}
	b.sessions[streamID] = conn
	b.mu.Unlock()

	if err := sendJSON(map[string]any{
		"type":     "vnc_ready",
		"streamId": streamID,
	}); err != nil {
		b.Close(streamID)
		return
	}

	go func() {
		defer b.removeAndClose(streamID, conn)
		buf := make([]byte, 32*1024)
		for {
			n, rerr := conn.Read(buf)
			if n > 0 {
				chunk := make([]byte, n)
				copy(chunk, buf[:n])
				if werr := sendBinary(agenthub.FrameFlagVNCData, chunk); werr != nil {
					return
				}
			}
			if rerr != nil {
				_ = sendJSON(map[string]any{
					"type":     "vnc_closed",
					"streamId": streamID,
				})
				return
			}
		}
	}()
}

func (b *localVNCBridge) Write(streamID string, data []byte) {
	if b == nil || streamID == "" || len(data) == 0 {
		return
	}
	b.mu.Lock()
	conn := b.sessions[streamID]
	b.mu.Unlock()
	if conn == nil {
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write(data); err != nil {
		b.Close(streamID)
	}
}

func (b *localVNCBridge) Close(streamID string) {
	if b == nil || streamID == "" {
		return
	}
	b.mu.Lock()
	conn := b.sessions[streamID]
	delete(b.sessions, streamID)
	b.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (b *localVNCBridge) CloseAll() {
	if b == nil {
		return
	}
	b.mu.Lock()
	conns := make([]net.Conn, 0, len(b.sessions))
	for id, c := range b.sessions {
		conns = append(conns, c)
		delete(b.sessions, id)
	}
	b.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (b *localVNCBridge) removeAndClose(streamID string, expected net.Conn) {
	b.mu.Lock()
	if cur, ok := b.sessions[streamID]; ok && cur == expected {
		delete(b.sessions, streamID)
	}
	b.mu.Unlock()
	_ = expected.Close()
}
