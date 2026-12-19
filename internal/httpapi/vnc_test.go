package httpapi

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"opsdeck/internal/agenthub"
)

func TestLocalVNCStatusAndBridgeRoundtrip(t *testing.T) {
	// 1. Mock local macOS Screen Sharing TCP server on 127.0.0.1:0
	vncLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer vncLn.Close()

	go func() {
		for {
			c, aerr := vncLn.Accept()
			if aerr != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.WriteString(conn, "RFB 003.889\n")
				buf := make([]byte, 256)
				for {
					n, rerr := conn.Read(buf)
					if n > 0 {
						_, _ = conn.Write(append([]byte("ACK:"), buf[:n]...))
					}
					if rerr != nil {
						return
					}
				}
			}(c)
		}
	}()

	// 2. Hub + mock Agent WS bridging Hub frames to the local VNC TCP server
	hub := agenthub.NewHub("test-secret")
	agentSrv := httptest.NewServer(http.HandlerFunc(hub.HandleWS))
	defer agentSrv.Close()

	agentWSURL := "ws" + strings.TrimPrefix(agentSrv.URL, "http")
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer test-secret")
	agentConn, _, err := websocket.DefaultDialer.Dial(agentWSURL, hdr)
	if err != nil {
		t.Fatalf("agent dial failed: %v", err)
	}
	defer agentConn.Close()

	if err := agentConn.WriteJSON(map[string]any{
		"type":         "register_tools",
		"deviceId":     "macbook",
		"vncAvailable": true,
		"tools":        []any{},
	}); err != nil {
		t.Fatal(err)
	}

	// Wait briefly for hub registration.
	for i := 0; i < 30; i++ {
		if ok, vnc := hub.VNCStatus(); ok && vnc {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	sessions := make(map[string]net.Conn)
	go func() {
		for {
			mt, raw, rerr := agentConn.ReadMessage()
			if rerr != nil {
				return
			}
			if mt == websocket.BinaryMessage && len(raw) >= 18 {
				sid := strings.TrimRight(string(raw[:16]), "\x00 ")
				if c := sessions[sid]; c != nil {
					_, _ = c.Write(raw[18:])
				}
				continue
			}
			var ctrl struct {
				Type     string `json:"type"`
				StreamID string `json:"streamId"`
			}
			if json.Unmarshal(raw, &ctrl) != nil {
				continue
			}
			switch ctrl.Type {
			case "vnc_open":
				c, derr := net.Dial("tcp", vncLn.Addr().String())
				if derr != nil {
					continue
				}
				sessions[ctrl.StreamID] = c
				_ = agentConn.WriteJSON(map[string]any{"type": "vnc_ready", "streamId": ctrl.StreamID})
				go func(sid string, tcpConn net.Conn) {
					buf := make([]byte, 1024)
					for {
						n, cerr := tcpConn.Read(buf)
						if n > 0 {
							frame := make([]byte, 18+n)
							copy(frame[:16], sid)
							binary.BigEndian.PutUint16(frame[16:18], agenthub.FrameFlagVNCData)
							copy(frame[18:], buf[:n])
							_ = agentConn.WriteMessage(websocket.BinaryMessage, frame)
						}
						if cerr != nil {
							_ = agentConn.WriteJSON(map[string]any{"type": "vnc_closed", "streamId": sid})
							return
						}
					}
				}(ctrl.StreamID, c)
			case "vnc_close":
				if c := sessions[ctrl.StreamID]; c != nil {
					_ = c.Close()
					delete(sessions, ctrl.StreamID)
				}
			}
		}
	}()

	// 3. Test /api/local/vnc/status
	srv := &Server{hub: hub}
	rec := httptest.NewRecorder()
	srv.handleLocalVNCStatus(rec, httptest.NewRequest(http.MethodGet, "/api/local/vnc/status", nil))
	var st struct {
		MacConnected bool `json:"macConnected"`
		VNCAvailable bool `json:"vncAvailable"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || !st.MacConnected || !st.VNCAvailable {
		t.Fatalf("unexpected vnc status: %s (%v)", rec.Body.String(), err)
	}

	// 4. Test /ws/local/vnc with binary subprotocol (as required by noVNC)
	browserSrv := httptest.NewServer(http.HandlerFunc(srv.handleLocalVNCWS))
	defer browserSrv.Close()

	dialer := websocket.Dialer{Subprotocols: []string{"binary"}}
	browserURL := "ws" + strings.TrimPrefix(browserSrv.URL, "http")
	bConn, resp, err := dialer.Dial(browserURL, nil)
	if err != nil {
		t.Fatalf("browser ws dial failed: %v", err)
	}
	defer bConn.Close()
	if resp == nil || bConn.Subprotocol() != "binary" {
		t.Fatalf("expected negotiated subprotocol 'binary', got %q", bConn.Subprotocol())
	}

	_ = bConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	mt, banner, err := bConn.ReadMessage()
	if err != nil || mt != websocket.BinaryMessage || string(banner) != "RFB 003.889\n" {
		t.Fatalf("expected RFB banner binary frame, got mt=%d body=%q err=%v", mt, string(banner), err)
	}

	if err := bConn.WriteMessage(websocket.BinaryMessage, []byte("RFB 003.008\n")); err != nil {
		t.Fatal(err)
	}
	mt, echoed, err := bConn.ReadMessage()
	if err != nil || mt != websocket.BinaryMessage || string(echoed) != "ACK:RFB 003.008\n" {
		t.Fatalf("expected ACK RFB response, got mt=%d body=%q err=%v", mt, string(echoed), err)
	}
}
