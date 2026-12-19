package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"opsdeck/internal/config"
)

type cliOptions struct {
	EnrollURL  string
	Token      string
	DeviceID   string
	Label      string
	Kind       string
	ConfigPath string
	Run        bool
}

type PersistentConfig struct {
	HubWSURL string `json:"hubWsUrl"`
	DeviceID string `json:"deviceId"`
	Token    string `json:"token"`
	Label    string `json:"label"`
	Kind     string `json:"kind"`
}

type AgentRuntimeConfig struct {
	config.AgentConfig
	DeviceID   string
	Label      string
	Kind       string
	ConfigPath string
}

func defaultPersistentConfigPath() string {
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "windows" {
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			return filepath.Join(appData, "opsdeck-agent", "config.json")
		}
		if home != "" {
			return filepath.Join(home, "AppData", "Roaming", "opsdeck-agent", "config.json")
		}
		return filepath.Join(".", "opsdeck-agent-config.json")
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "opsdeck-agent", "config.json")
	}
	if home != "" {
		return filepath.Join(home, ".config", "opsdeck-agent", "config.json")
	}
	return filepath.Join(".", ".opsdeck-agent.json")
}

func resolveConfigPath(explicit string) string {
	if p := strings.TrimSpace(explicit); p != "" {
		return p
	}
	return defaultPersistentConfigPath()
}

func readPersistentConfig(path string) (PersistentConfig, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return PersistentConfig{}, false, nil
		}
		return PersistentConfig{}, false, err
	}
	var pc PersistentConfig
	if err := json.Unmarshal(raw, &pc); err != nil {
		return PersistentConfig{}, false, fmt.Errorf("invalid config JSON in %s: %w", path, err)
	}
	return pc, true, nil
}

func writePersistentConfig(path string, pc PersistentConfig) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config dir %s: %w", dir, err)
	}
	data, err := json.MarshalIndent(pc, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func sanitizeDeviceID(raw, fallback string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "" {
		return fallback
	}
	var b strings.Builder
	lastDash := false
	for _, ch := range low {
		isAlnum := (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')
		if isAlnum {
			b.WriteRune(ch)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return fallback
	}
	if len(out) > 48 {
		out = strings.Trim(out[:48], "-")
	}
	if out == "" {
		return fallback
	}
	return out
}

func defaultKindForOS(goos string) string {
	if goos == "linux" {
		return "server"
	}
	return "workstation"
}

func defaultLabelForOS(goos, hostname, deviceID string) string {
	if goos == "darwin" && (deviceID == "" || deviceID == "macbook") {
		return "MacBook (Local Agent)"
	}
	host := strings.TrimSpace(hostname)
	if host == "" {
		host = deviceID
	}
	switch goos {
	case "windows":
		return host + " (Windows)"
	case "linux":
		return host + " (Linux)"
	case "darwin":
		return host + " (macOS)"
	default:
		return host
	}
}

func defaultDeviceIDForOS(goos, hostname string) string {
	if goos == "darwin" {
		return "macbook"
	}
	fallback := "host"
	switch goos {
	case "windows":
		fallback = "windows-pc"
	case "linux":
		fallback = "linux-server"
	}
	return sanitizeDeviceID(hostname, fallback)
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func loadRuntimeConfig(opts cliOptions) (AgentRuntimeConfig, error) {
	base := config.LoadAgentConfig()
	if base.AgentSecret == "" {
		base.AgentSecret = firstNonEmptyEnv("AGENT_SECRET")
	}
	if strings.TrimSpace(os.Getenv("DOCKER_HOST")) == "" {
		switch runtime.GOOS {
		case "linux":
			base.DockerHost = "unix:///var/run/docker.sock"
		case "windows":
			base.DockerHost = ""
		}
	}
	if runtime.GOOS != "darwin" && strings.TrimSpace(os.Getenv("OPSDECK_TTS_ENABLED")) == "" {
		base.TTSEnabled = false
	}

	cfgPath := resolveConfigPath(opts.ConfigPath)
	pc, exists, err := readPersistentConfig(cfgPath)
	if err != nil {
		return AgentRuntimeConfig{}, err
	}
	if !exists && strings.TrimSpace(opts.ConfigPath) != "" {
		return AgentRuntimeConfig{}, fmt.Errorf("config file not found: %s", cfgPath)
	}

	rt := AgentRuntimeConfig{
		AgentConfig: base,
		ConfigPath:  cfgPath,
	}

	if exists {
		if v := strings.TrimSpace(pc.HubWSURL); v != "" {
			rt.HubWSURL = v
		}
		if v := strings.TrimSpace(pc.Token); v != "" {
			rt.AgentSecret = v
		}
		rt.DeviceID = strings.TrimSpace(pc.DeviceID)
		rt.Label = strings.TrimSpace(pc.Label)
		rt.Kind = strings.TrimSpace(pc.Kind)
	}

	if rt.DeviceID == "" {
		rt.DeviceID = firstNonEmptyEnv("OPSDECK_DEVICE_ID")
	}
	if rt.Label == "" {
		rt.Label = firstNonEmptyEnv("OPSDECK_DEVICE_LABEL")
	}
	if rt.Kind == "" {
		rt.Kind = firstNonEmptyEnv("OPSDECK_DEVICE_KIND")
	}

	if v := strings.TrimSpace(opts.DeviceID); v != "" {
		rt.DeviceID = v
	}
	if v := strings.TrimSpace(opts.Label); v != "" {
		rt.Label = v
	}
	if v := strings.TrimSpace(opts.Kind); v != "" {
		rt.Kind = v
	}

	hostname, _ := os.Hostname()
	if rt.DeviceID == "" {
		rt.DeviceID = defaultDeviceIDForOS(runtime.GOOS, hostname)
	}
	if rt.Kind == "" {
		rt.Kind = defaultKindForOS(runtime.GOOS)
	}
	if rt.Label == "" {
		rt.Label = defaultLabelForOS(runtime.GOOS, hostname, rt.DeviceID)
	}

	return rt, nil
}

func runEnrollment(ctx context.Context, opts cliOptions) (PersistentConfig, string, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(opts.EnrollURL), "/")
	token := strings.TrimSpace(opts.Token)
	if baseURL == "" || token == "" {
		return PersistentConfig{}, "", errors.New("both --enroll <hub-base-url> and --token <enrollment-token> are required")
	}

	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return PersistentConfig{}, "", fmt.Errorf("invalid --enroll URL %q (expected http:// or https://)", opts.EnrollURL)
	}
	endpoint := baseURL + "/api/enroll/exchange"

	hostname, _ := os.Hostname()
	reqBody := map[string]any{
		"token":    token,
		"os":       runtime.GOOS,
		"arch":     runtime.GOARCH,
		"hostname": hostname,
	}
	if v := strings.TrimSpace(opts.DeviceID); v != "" {
		reqBody["deviceId"] = v
	}
	if v := strings.TrimSpace(opts.Label); v != "" {
		reqBody["label"] = v
	}
	if v := strings.TrimSpace(opts.Kind); v != "" {
		reqBody["kind"] = v
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return PersistentConfig{}, "", err
	}

	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return PersistentConfig{}, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return PersistentConfig{}, "", fmt.Errorf("POST %s failed: %w", endpoint, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return PersistentConfig{}, "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(body))
		if msg == "" {
			msg = resp.Status
		}
		return PersistentConfig{}, "", fmt.Errorf("enrollment exchange failed (%d): %s", resp.StatusCode, msg)
	}

	var out PersistentConfig
	if err := json.Unmarshal(body, &out); err != nil {
		return PersistentConfig{}, "", fmt.Errorf("decode enrollment response: %w", err)
	}
	if strings.TrimSpace(out.HubWSURL) == "" || strings.TrimSpace(out.Token) == "" {
		return PersistentConfig{}, "", errors.New("enrollment response missing hubWsUrl or token")
	}
	if strings.TrimSpace(out.DeviceID) == "" {
		if v := strings.TrimSpace(opts.DeviceID); v != "" {
			out.DeviceID = v
		} else {
			out.DeviceID = defaultDeviceIDForOS(runtime.GOOS, hostname)
		}
	}
	if strings.TrimSpace(out.Kind) == "" {
		if v := strings.TrimSpace(opts.Kind); v != "" {
			out.Kind = v
		} else {
			out.Kind = defaultKindForOS(runtime.GOOS)
		}
	}
	if strings.TrimSpace(out.Label) == "" {
		if v := strings.TrimSpace(opts.Label); v != "" {
			out.Label = v
		} else {
			out.Label = defaultLabelForOS(runtime.GOOS, hostname, out.DeviceID)
		}
	}

	cfgPath := resolveConfigPath(opts.ConfigPath)
	if err := writePersistentConfig(cfgPath, out); err != nil {
		return PersistentConfig{}, "", err
	}
	return out, cfgPath, nil
}

func buildWSURLWithDeviceID(baseWSURL, deviceID string) string {
	trimmed := strings.TrimSpace(baseWSURL)
	devID := strings.TrimSpace(deviceID)
	if trimmed == "" || devID == "" {
		return trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	q := u.Query()
	if strings.TrimSpace(q.Get("deviceId")) == "" {
		q.Set("deviceId", devID)
		u.RawQuery = q.Encode()
	}
	return u.String()
}
