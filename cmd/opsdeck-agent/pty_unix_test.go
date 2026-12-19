//go:build darwin || linux

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUnixPTYInteractiveSessionResizeAndClose(t *testing.T) {
	mgr := newLocalPTYManager()
	defer mgr.CloseAll()

	var (
		mu       sync.Mutex
		outBuf   bytes.Buffer
		events   []map[string]any
		readyCh  = make(chan struct{}, 1)
		closedCh = make(chan struct{}, 1)
	)

	sendBinary := func(flags uint16, payload []byte) error {
		if flags != FrameFlagPTYData {
			t.Errorf("unexpected PTY binary flag: 0x%04x", flags)
		}
		mu.Lock()
		outBuf.Write(payload)
		mu.Unlock()
		return nil
	}
	sendJSON := func(msg map[string]any) error {
		mu.Lock()
		events = append(events, msg)
		mu.Unlock()
		switch msg["type"] {
		case "pty_ready":
			select {
			case readyCh <- struct{}{}:
			default:
			}
		case "pty_close":
			select {
			case closedCh <- struct{}{}:
			default:
			}
		}
		return nil
	}

	go mgr.Open("pty-test-1", 80, 24, "/bin/sh", sendBinary, sendJSON)

	select {
	case <-readyCh:
	case <-time.After(3 * time.Second):
		mu.Lock()
		evJSON, _ := json.Marshal(events)
		mu.Unlock()
		t.Fatalf("timed out waiting for pty_ready, events=%s", evJSON)
	}

	mgr.Write("pty-test-1", []byte("echo PTY_HELLO_42\n"))
	mgr.Write("pty-test-1", []byte("stty size\n"))

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		txt := outBuf.String()
		mu.Unlock()
		if strings.Contains(txt, "PTY_HELLO_42") && strings.Contains(txt, "24 80") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	mu.Lock()
	txt := outBuf.String()
	mu.Unlock()
	if !strings.Contains(txt, "PTY_HELLO_42") || !strings.Contains(txt, "24 80") {
		t.Fatalf("expected PTY_HELLO_42 and initial size '24 80', got output:\n%s", txt)
	}

	mgr.Resize("pty-test-1", 120, 40)
	mgr.Write("pty-test-1", []byte("stty size\n"))

	deadline2 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline2) {
		mu.Lock()
		txt = outBuf.String()
		mu.Unlock()
		if strings.Contains(txt, "40 120") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(txt, "40 120") {
		t.Fatalf("expected resized '40 120', got output:\n%s", txt)
	}

	mgr.Write("pty-test-1", []byte("exit 0\n"))
	select {
	case <-closedCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for pty_close")
	}
}

func TestUnixPTYBadShellEmitsError(t *testing.T) {
	mgr := newLocalPTYManager()
	defer mgr.CloseAll()

	errCh := make(chan string, 1)
	mgr.Open(
		"pty-bad-1",
		80,
		24,
		"/nonexistent/opsdeck/shell",
		func(_ uint16, _ []byte) error { return nil },
		func(msg map[string]any) error {
			if msg["type"] == "pty_error" {
				if e, _ := msg["error"].(string); e != "" {
					errCh <- e
				}
			}
			return nil
		},
	)

	select {
	case errMsg := <-errCh:
		if errMsg == "" {
			t.Fatalf("expected non-empty pty_error")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for pty_error")
	}
}
