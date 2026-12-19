package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"opsdeck/internal/backup"

	"github.com/gorilla/websocket"
)

type hpAgentClient struct {
	cfg        HPConfig
	httpClient *http.Client
	wsDialer   *websocket.Dialer
	syncMgr    *SyncManager
	backupMgr  *FollowerBackupManager
	rootCtx    context.Context

	connMu  sync.Mutex
	writeMu sync.Mutex
	conn    *websocket.Conn
}

func (a *hpAgentClient) setConn(c *websocket.Conn) {
	a.connMu.Lock()
	a.conn = c
	a.connMu.Unlock()
}

func (a *hpAgentClient) getConn() *websocket.Conn {
	a.connMu.Lock()
	c := a.conn
	a.connMu.Unlock()
	return c
}

func (a *hpAgentClient) isWSConnected() bool {
	return a.getConn() != nil
}

func (a *hpAgentClient) writeJSON(c *websocket.Conn, payload any) error {
	if c == nil {
		return nil
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	_ = c.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return c.WriteJSON(payload)
}

func (a *hpAgentClient) sendRegister(c *websocket.Conn) {
	if err := a.writeJSON(c, map[string]any{
		"type":         "register_tools",
		"deviceId":     a.cfg.DeviceID,
		"label":        a.cfg.DeviceLabel,
		"ttsAvailable": false,
		"vncAvailable": false,
		"tools":        []any{},
	}); err != nil {
		log.Printf("[opsdeck-hp-agent] register_tools failed: %v", err)
	}
}

func (a *hpAgentClient) pushTelemetry(ctx context.Context, c *websocket.Conn) {
	snap := collectStandbySnapshot(ctx, a.cfg, a.httpClient, a.syncMgr)
	if err := a.writeJSON(c, map[string]any{
		"type":     "standby_telemetry",
		"deviceId": a.cfg.DeviceID,
		"standby":  snap,
	}); err != nil {
		log.Printf("[opsdeck-hp-agent] telemetry send failed: %v", err)
	}
}

func (a *hpAgentClient) handleCommand(ctx context.Context, c *websocket.Conn, reqID, kind string) {
	switch kind {
	case "refresh":
		snap := collectStandbySnapshot(ctx, a.cfg, a.httpClient, a.syncMgr)
		_ = a.writeJSON(c, map[string]any{
			"type":     "standby_telemetry",
			"deviceId": a.cfg.DeviceID,
			"standby":  snap,
		})
		_ = a.writeJSON(c, map[string]any{
			"type":  "cmd_result",
			"reqId": reqID,
			"ok":    true,
			"data":  snap,
		})
	case "sync_now":
		done := make(chan struct{}, 1)
		go func() {
			defer close(done)
			a.syncMgr.RunSync(ctx)
			if cur := a.getConn(); cur != nil {
				a.pushTelemetry(ctx, cur)
			}
		}()
		select {
		case <-done:
		case <-time.After(4 * time.Second):
		}
		if cur := a.getConn(); cur != nil {
			a.pushTelemetry(ctx, cur)
		}
		_ = a.writeJSON(c, map[string]any{
			"type":  "cmd_result",
			"reqId": reqID,
			"ok":    true,
			"data":  a.syncMgr.Status(),
		})
	case "sync_backup_config":
		if a.backupMgr == nil {
			_ = a.writeJSON(c, map[string]any{
				"type":  "cmd_result",
				"reqId": reqID,
				"ok":    false,
				"error": "backup manager unavailable",
			})
			return
		}
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		summary, err := a.backupMgr.SyncConfig(sctx)
		cancel()
		if err != nil {
			_ = a.writeJSON(c, map[string]any{
				"type":  "cmd_result",
				"reqId": reqID,
				"ok":    false,
				"error": err.Error(),
			})
			return
		}
		_ = a.writeJSON(c, map[string]any{
			"type":  "cmd_result",
			"reqId": reqID,
			"ok":    true,
			"data":  summary,
		})
	case "backup_now":
		if a.backupMgr == nil {
			_ = a.writeJSON(c, map[string]any{
				"type":  "cmd_result",
				"reqId": reqID,
				"ok":    false,
				"error": "backup manager unavailable",
			})
			return
		}
		if !a.backupMgr.Store().HasRcloneConfig() && a.cfg.HubHTTPURL != "" {
			sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			_, _ = a.backupMgr.SyncConfig(sctx)
			cancel()
		}
		runCtx := a.rootCtx
		if runCtx == nil {
			runCtx = ctx
		}
		pipeline, err := a.backupMgr.TriggerBackup(runCtx)
		if err != nil {
			_ = a.writeJSON(c, map[string]any{
				"type":  "cmd_result",
				"reqId": reqID,
				"ok":    false,
				"error": err.Error(),
			})
			return
		}
		_ = a.writeJSON(c, map[string]any{
			"type":  "cmd_result",
			"reqId": reqID,
			"ok":    true,
			"data": map[string]any{
				"ok":       true,
				"runner":   backup.RunnerOppoA58,
				"pipeline": pipeline,
			},
		})
	case "verify_backup":
		if a.backupMgr == nil {
			_ = a.writeJSON(c, map[string]any{
				"type":  "cmd_result",
				"reqId": reqID,
				"ok":    false,
				"error": "backup manager unavailable",
			})
			return
		}
		vBase := a.rootCtx
		if vBase == nil {
			vBase = ctx
		}
		vctx, cancel := context.WithTimeout(vBase, 30*time.Minute)
		res, err := a.backupMgr.VerifyIntegrity(vctx)
		cancel()
		if err != nil {
			_ = a.writeJSON(c, map[string]any{
				"type":  "cmd_result",
				"reqId": reqID,
				"ok":    false,
				"error": err.Error(),
				"data":  res,
			})
			return
		}
		_ = a.writeJSON(c, map[string]any{
			"type":  "cmd_result",
			"reqId": reqID,
			"ok":    true,
			"data":  res,
		})
	default:
		_ = a.writeJSON(c, map[string]any{
			"type":  "cmd_result",
			"reqId": reqID,
			"ok":    false,
			"error": "unknown standby command: " + kind,
		})
	}
}

func (a *hpAgentClient) runSession(ctx context.Context) error {
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+a.cfg.AgentSecret)
	hdr.Set("X-OpsDeck-Device-ID", a.cfg.DeviceID)

	conn, _, err := a.wsDialer.DialContext(ctx, a.cfg.HubWSURL, hdr)
	if err != nil {
		return err
	}
	defer func() {
		a.setConn(nil)
		_ = conn.Close()
	}()

	a.setConn(conn)
	log.Printf("[opsdeck-hp-agent] Connected to %s as %s", a.cfg.HubWSURL, a.cfg.DeviceID)
	a.sendRegister(conn)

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

	go a.pushTelemetry(sessionCtx, conn)
	if a.backupMgr != nil {
		go func() {
			sctx, cancel := context.WithTimeout(sessionCtx, 30*time.Second)
			defer cancel()
			if _, err := a.backupMgr.SyncConfig(sctx); err != nil {
				log.Printf("[opsdeck-hp-agent] backup config sync on connect failed: %v", err)
			}
		}()
	}

	go func() {
		telTicker := time.NewTicker(a.cfg.TelemetryInterval)
		pingTicker := time.NewTicker(25 * time.Second)
		syncTicker := time.NewTicker(a.cfg.SyncInterval)
		initSyncTimer := time.NewTimer(15 * time.Second)
		defer telTicker.Stop()
		defer pingTicker.Stop()
		defer syncTicker.Stop()
		defer initSyncTimer.Stop()

		for {
			select {
			case <-sessionCtx.Done():
				return
			case <-telTicker.C:
				a.pushTelemetry(sessionCtx, conn)
			case <-initSyncTimer.C:
				go func() {
					a.syncMgr.RunSync(sessionCtx)
					a.pushTelemetry(sessionCtx, conn)
				}()
			case <-syncTicker.C:
				go func() {
					a.syncMgr.RunSync(sessionCtx)
					a.pushTelemetry(sessionCtx, conn)
				}()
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
		if msgType != websocket.TextMessage {
			continue
		}

		var msg struct {
			Type  string `json:"type"`
			ReqID string `json:"reqId"`
			Kind  string `json:"kind"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			log.Printf("[opsdeck-hp-agent] invalid message: %v", err)
			continue
		}
		if msg.Type == "cmd" && msg.ReqID != "" && msg.Kind != "" {
			go a.handleCommand(sessionCtx, conn, msg.ReqID, msg.Kind)
		}
	}
}

func main() {
	checkOnly := flag.Bool("check", false, "collect standby telemetry once, print JSON, and exit")
	flag.Parse()

	cfg := loadHPConfig()
	dialFn, tlsCfg := initTermuxNetwork()
	httpClient := newAgentHTTPClient(dialFn, tlsCfg)
	syncMgr := NewSyncManager(cfg, httpClient)

	if *checkOnly {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		snap := collectStandbySnapshot(ctx, cfg, httpClient, syncMgr)
		raw, _ := json.MarshalIndent(snap, "", "  ")
		fmt.Println(string(raw))
		return
	}

	if cfg.AgentSecret == "" {
		log.Fatal("[opsdeck-hp-agent] OPSDECK_AGENT_SECRET is required")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	agent := &hpAgentClient{
		cfg:        cfg,
		httpClient: httpClient,
		wsDialer:   newAgentWSDialer(dialFn, tlsCfg),
		syncMgr:    syncMgr,
		rootCtx:    ctx,
	}
	backupMgr, err := NewFollowerBackupManager(cfg, httpClient, "", nil, agent.isWSConnected)
	if err != nil {
		log.Printf("[opsdeck-hp-agent] Warning: backup manager init failed: %v", err)
	} else {
		agent.backupMgr = backupMgr
		go backupMgr.StartFollowerLoop(ctx, defaultFollowerCheckInterval)
	}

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
		log.Printf("[opsdeck-hp-agent] Disconnected (%v), reconnecting in %s", err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}
