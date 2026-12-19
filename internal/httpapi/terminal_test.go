package httpapi

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
	"opsdeck/internal/config"
)

func TestClampTermSize(t *testing.T) {
	if c, r := clampTermSize(0, -1); c != 100 || r != 30 {
		t.Fatalf("expected default (100,30), got (%d,%d)", c, r)
	}
	if c, r := clampTermSize(5, 2); c != 20 || r != 5 {
		t.Fatalf("expected min clamped (20,5), got (%d,%d)", c, r)
	}
	if c, r := clampTermSize(999, 500); c != 400 || r != 120 {
		t.Fatalf("expected max clamped (400,120), got (%d,%d)", c, r)
	}
}

func TestHandleRemoteTerminalWSAndStatus(t *testing.T) {
	// Generate ephemeral SSH server host key and client ed25519 keypair.
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}

	clientPubRaw, clientPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientSSHPub, err := ssh.NewPublicKey(clientPubRaw)
	if err != nil {
		t.Fatal(err)
	}

	pemBlock, err := ssh.MarshalPrivateKey(clientPriv, "test-terminal")
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(pemBlock), 0o600); err != nil {
		t.Fatal(err)
	}

	sshSrvCfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), clientSSHPub.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, os.ErrPermission
		},
	}
	sshSrvCfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, chans, reqs, serr := ssh.NewServerConn(c, sshSrvCfg)
				if serr != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					if ch.ChannelType() != "session" {
						_ = ch.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					channel, requests, rerr := ch.Accept()
					if rerr != nil {
						return
					}
					go func() {
						defer channel.Close()
						for req := range requests {
							switch req.Type {
							case "pty-req", "window-change":
								if req.WantReply {
									_ = req.Reply(true, nil)
								}
							case "shell":
								if req.WantReply {
									_ = req.Reply(true, nil)
								}
								_, _ = io.WriteString(channel, "welcome-neolite\r\n")
								go func() {
									buf := make([]byte, 512)
									for {
										n, readErr := channel.Read(buf)
										if n > 0 {
											chunk := string(buf[:n])
											_, _ = io.WriteString(channel, "echo:"+chunk)
											if strings.Contains(chunk, "exit") {
												_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
												_ = channel.Close()
												return
											}
										}
										if readErr != nil {
											return
										}
									}
								}()
							default:
								if req.WantReply {
									_ = req.Reply(false, nil)
								}
							}
						}
					}()
				}
			}(conn)
		}
	}()

	tcpAddr := ln.Addr().(*net.TCPAddr)
	srv := &Server{
		cfg: config.ServerConfig{
			SSHUser:        "deploy",
			SSHHost:        "127.0.0.1",
			SSHConnectHost: "127.0.0.1",
			SSHPort:        tcpAddr.Port,
			SSHKeyPath:     keyPath,
		},
	}

	// Verify status endpoint reports available=true.
	rec := httptest.NewRecorder()
	srv.handleRemoteTerminalStatus(rec, httptest.NewRequest(http.MethodGet, "/api/remote/neolite/terminal/status", nil))
	var statusBody struct {
		Available bool `json:"available"`
		Port      int  `json:"port"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &statusBody); err != nil || !statusBody.Available || statusBody.Port != tcpAddr.Port {
		t.Fatalf("unexpected status response: %s (%v)", rec.Body.String(), err)
	}

	// Verify WebSocket SSH shell roundtrip.
	wsSrv := httptest.NewServer(http.HandlerFunc(srv.handleRemoteTerminalWS))
	defer wsSrv.Close()

	wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http") + "/?cols=90&rows=28"
	wsConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial failed: %v", err)
	}
	defer wsConn.Close()

	_ = wsConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, readyRaw, err := wsConn.ReadMessage()
	if err != nil || !strings.Contains(string(readyRaw), `"type":"ready"`) {
		t.Fatalf("expected ready message, got %q err=%v", string(readyRaw), err)
	}

	if err := wsConn.WriteJSON(map[string]any{"type": "resize", "cols": 110, "rows": 35}); err != nil {
		t.Fatal(err)
	}
	if err := wsConn.WriteJSON(map[string]any{"type": "input", "data": "uname\n"}); err != nil {
		t.Fatal(err)
	}

	var output strings.Builder
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		msgType, data, rerr := wsConn.ReadMessage()
		if rerr != nil {
			t.Fatalf("read failed while waiting for echo: %v (got %q)", rerr, output.String())
		}
		if msgType == websocket.BinaryMessage {
			output.Write(data)
			if strings.Contains(output.String(), "welcome-neolite") && strings.Contains(output.String(), "echo:uname") {
				break
			}
		}
	}
	if !strings.Contains(output.String(), "echo:uname") {
		t.Fatalf("expected echoed uname output, got %q", output.String())
	}

	_ = wsConn.WriteJSON(map[string]any{"type": "input", "data": "exit\n"})
	for {
		msgType, data, rerr := wsConn.ReadMessage()
		if rerr != nil {
			break
		}
		if msgType == websocket.TextMessage && strings.Contains(string(data), `"type":"exit"`) {
			return
		}
	}
}
