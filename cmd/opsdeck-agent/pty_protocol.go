package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
)

const FrameFlagPTYData = uint16(0x0020)

// encodeStreamBinaryFrame packs a 16-byte streamId header, 2-byte big-endian flags, and payload.
func encodeStreamBinaryFrame(streamID string, flags uint16, payload []byte) []byte {
	out := make([]byte, 18+len(payload))
	n := len(streamID)
	if n > 16 {
		n = 16
	}
	copy(out[:16], streamID[:n])
	binary.BigEndian.PutUint16(out[16:18], flags)
	copy(out[18:], payload)
	return out
}

// decodeStreamBinaryFrame unpacks a multiplexed binary WS frame into streamId, flags, and payload.
func decodeStreamBinaryFrame(raw []byte) (streamID string, flags uint16, payload []byte, ok bool) {
	if len(raw) < 18 {
		return "", 0, nil, false
	}
	end := 16
	for end > 0 && (raw[end-1] == 0 || raw[end-1] == ' ') {
		end--
	}
	streamID = string(raw[:end])
	flags = binary.BigEndian.Uint16(raw[16:18])
	payload = raw[18:]
	return streamID, flags, payload, streamID != ""
}

type ptySession interface {
	io.ReadWriteCloser
	Resize(cols, rows int) error
	Wait() (exitCode int, err error)
	Shell() string
}

type activePTY struct {
	streamID    string
	sess        ptySession
	writeMu     sync.Mutex
	mu          sync.Mutex
	closedByHub bool
	closeReason string
}

type localPTYManager struct {
	mu       sync.Mutex
	sessions map[string]*activePTY
}

func newLocalPTYManager() *localPTYManager {
	return &localPTYManager{
		sessions: make(map[string]*activePTY),
	}
}

func clampPTYDimensions(cols, rows int) (int, int) {
	if cols <= 0 {
		cols = 80
	} else if cols < 10 {
		cols = 10
	} else if cols > 500 {
		cols = 500
	}
	if rows <= 0 {
		rows = 24
	} else if rows < 4 {
		rows = 4
	} else if rows > 200 {
		rows = 200
	}
	return cols, rows
}

func (m *localPTYManager) Open(
	streamID string,
	cols, rows int,
	shell string,
	sendBinary func(flags uint16, payload []byte) error,
	sendJSON func(map[string]any) error,
) {
	if m == nil || strings.TrimSpace(streamID) == "" {
		return
	}
	cols, rows = clampPTYDimensions(cols, rows)

	sess, err := openPlatformPTY(cols, rows, strings.TrimSpace(shell))
	if err != nil {
		_ = sendJSON(map[string]any{
			"type":     "pty_error",
			"streamId": streamID,
			"error":    err.Error(),
		})
		return
	}

	entry := &activePTY{
		streamID: streamID,
		sess:     sess,
	}

	m.mu.Lock()
	if old, ok := m.sessions[streamID]; ok {
		old.mu.Lock()
		old.closedByHub = true
		old.closeReason = "replaced by new session"
		old.mu.Unlock()
		_ = old.sess.Close()
	}
	m.sessions[streamID] = entry
	m.mu.Unlock()

	if err := sendJSON(map[string]any{
		"type":     "pty_ready",
		"streamId": streamID,
		"shell":    sess.Shell(),
		"cols":     cols,
		"rows":     rows,
	}); err != nil {
		m.Close(streamID, "send pty_ready failed")
		return
	}

	go func() {
		buf := make([]byte, 16*1024)
		var readErr error
		for {
			n, rerr := sess.Read(buf)
			if n > 0 {
				chunk := make([]byte, n)
				copy(chunk, buf[:n])
				if werr := sendBinary(FrameFlagPTYData, chunk); werr != nil {
					readErr = werr
					break
				}
			}
			if rerr != nil {
				readErr = rerr
				break
			}
		}

		exitCode, waitErr := sess.Wait()
		_ = sess.Close()

		m.mu.Lock()
		if cur, ok := m.sessions[streamID]; ok && cur == entry {
			delete(m.sessions, streamID)
		}
		m.mu.Unlock()

		entry.mu.Lock()
		hubClosed := entry.closedByHub
		reason := entry.closeReason
		entry.mu.Unlock()

		if !hubClosed {
			if reason == "" {
				if waitErr == nil {
					reason = fmt.Sprintf("process exited (%d)", exitCode)
				} else if readErr != nil && readErr != io.EOF {
					reason = fmt.Sprintf("pty closed: %v", readErr)
				} else {
					reason = "eof"
				}
			}
			_ = sendJSON(map[string]any{
				"type":     "pty_close",
				"streamId": streamID,
				"reason":   reason,
			})
		}
	}()
}

func (m *localPTYManager) Write(streamID string, data []byte) {
	if m == nil || streamID == "" || len(data) == 0 {
		return
	}
	m.mu.Lock()
	entry := m.sessions[streamID]
	m.mu.Unlock()
	if entry == nil {
		return
	}
	entry.writeMu.Lock()
	_, err := entry.sess.Write(data)
	entry.writeMu.Unlock()
	if err != nil {
		log.Printf("[opsdeck-pty] write failed (%s): %v", streamID, err)
		m.Close(streamID, err.Error())
	}
}

func (m *localPTYManager) Resize(streamID string, cols, rows int) {
	if m == nil || streamID == "" {
		return
	}
	cols, rows = clampPTYDimensions(cols, rows)
	m.mu.Lock()
	entry := m.sessions[streamID]
	m.mu.Unlock()
	if entry == nil {
		return
	}
	if err := entry.sess.Resize(cols, rows); err != nil {
		log.Printf("[opsdeck-pty] resize failed (%s): %v", streamID, err)
	}
}

func (m *localPTYManager) Close(streamID, reason string) {
	if m == nil || streamID == "" {
		return
	}
	m.mu.Lock()
	entry := m.sessions[streamID]
	if entry != nil {
		delete(m.sessions, streamID)
	}
	m.mu.Unlock()
	if entry != nil {
		entry.mu.Lock()
		entry.closedByHub = true
		if reason != "" {
			entry.closeReason = reason
		}
		entry.mu.Unlock()
		_ = entry.sess.Close()
	}
}

func (m *localPTYManager) CloseAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	entries := make([]*activePTY, 0, len(m.sessions))
	for id, entry := range m.sessions {
		entries = append(entries, entry)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	for _, entry := range entries {
		entry.mu.Lock()
		entry.closedByHub = true
		entry.closeReason = "agent disconnected"
		entry.mu.Unlock()
		_ = entry.sess.Close()
	}
}
