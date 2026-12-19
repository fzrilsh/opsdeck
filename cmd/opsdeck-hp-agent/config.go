package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"opsdeck/internal/config"
)

type HPConfig struct {
	HubWSURL          string
	HubHTTPURL        string
	AgentSecret       string
	DeviceID          string
	DeviceLabel       string
	SrvDir            string
	ServiceDir        string
	PGHost            string
	PGPort            int
	PGUser            string
	TelemetryInterval time.Duration
	SyncInterval      time.Duration
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envDurationSeconds(key string, fallback time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
			return time.Duration(secs) * time.Second
		}
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return fallback
}

func deriveHubHTTPURL(wsURL string) string {
	u := strings.TrimSpace(wsURL)
	switch {
	case strings.HasPrefix(u, "wss://"):
		u = "https://" + strings.TrimPrefix(u, "wss://")
	case strings.HasPrefix(u, "ws://"):
		u = "http://" + strings.TrimPrefix(u, "ws://")
	}
	if idx := strings.Index(u, "/api/agent/ws"); idx >= 0 {
		u = u[:idx]
	}
	return strings.TrimRight(u, "/")
}

func loadHPConfig() HPConfig {
	homeDir, _ := os.UserHomeDir()
	if homeDir == "" {
		homeDir = os.Getenv("HOME")
	}
	if explicitEnv := strings.TrimSpace(os.Getenv("OPSDECK_HP_ENV_FILE")); explicitEnv != "" {
		config.LoadDotEnv(explicitEnv)
	}
	if homeDir != "" {
		config.LoadDotEnv(filepath.Join(homeDir, ".config", "opsdeck", "hp-agent.env"))
	}
	config.LoadDotEnv(".env.hp-agent")

	srvDir := strings.TrimSpace(os.Getenv("OPSDECK_HP_SRV_DIR"))
	if srvDir == "" {
		if homeDir != "" {
			srvDir = filepath.Join(homeDir, "srv")
		} else {
			srvDir = "/data/data/com.termux/files/home/srv"
		}
	}

	serviceDir := strings.TrimSpace(os.Getenv("OPSDECK_HP_SERVICE_DIR"))
	if serviceDir == "" {
		if prefix := strings.TrimSpace(os.Getenv("PREFIX")); prefix != "" {
			serviceDir = filepath.Join(prefix, "var", "service")
		} else {
			serviceDir = "/data/data/com.termux/files/usr/var/service"
		}
	}

	hubWS := envOr("OPSDECK_HUB_WS_URL", "ws://localhost:8000/api/agent/ws?deviceId=standby")
	hubHTTP := strings.TrimSpace(os.Getenv("OPSDECK_HUB_HTTP_URL"))
	if hubHTTP == "" {
		hubHTTP = deriveHubHTTPURL(hubWS)
	}

	pgPort := 5432
	if p := strings.TrimSpace(os.Getenv("OPSDECK_HP_PG_PORT")); p != "" {
		if parsed, err := strconv.Atoi(p); err == nil && parsed > 0 {
			pgPort = parsed
		}
	}

	return HPConfig{
		HubWSURL:          hubWS,
		HubHTTPURL:        strings.TrimRight(hubHTTP, "/"),
		AgentSecret:       strings.TrimSpace(os.Getenv("OPSDECK_AGENT_SECRET")),
		DeviceID:          envOr("OPSDECK_DEVICE_ID", "oppo-a58"),
		DeviceLabel:       envOr("OPSDECK_DEVICE_LABEL", "OPPO A58 Standby"),
		SrvDir:            srvDir,
		ServiceDir:        serviceDir,
		PGHost:            envOr("OPSDECK_HP_PG_HOST", "127.0.0.1"),
		PGPort:            pgPort,
		PGUser:            strings.TrimSpace(os.Getenv("OPSDECK_HP_PG_USER")),
		TelemetryInterval: envDurationSeconds("OPSDECK_HP_TELEMETRY_SEC", 15*time.Second),
		SyncInterval:      envDurationSeconds("OPSDECK_HP_SYNC_SEC", 30*time.Minute),
	}
}
