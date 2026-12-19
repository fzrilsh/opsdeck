package prbot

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
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"opsdeck/internal/db"
	"opsdeck/internal/domain"
)

const prbotSettingKey = "prbot_config"

var (
	ErrSessionExpired = errors.New("PR Automation session expired (401)")
	ErrDisabled       = errors.New("PR Automation integration is disabled or not configured")
	sidCookieRe       = regexp.MustCompile(`prbot_sid=([^;,\s]+)`)
)

// Config represents the dynamic PR Bot integration configuration.
type Config struct {
	Enabled   bool   `json:"enabled"`
	BaseURL   string `json:"baseUrl"`
	PublicURL string `json:"publicUrl"`
	HasCookie bool   `json:"hasCookie"`
}

type persistedConfig struct {
	Enabled   *bool  `json:"enabled,omitempty"`
	BaseURL   string `json:"baseUrl,omitempty"`
	PublicURL string `json:"publicUrl,omitempty"`
	Cookie    string `json:"cookie,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

type Client struct {
	enabled        bool
	baseURL        string
	publicURL      string
	fallbackCookie string
	cookie         string
	sessionFile    string
	configFile     string
	pg             *db.DB
	httpClient     *http.Client
	mu             sync.RWMutex
}

func NewClient(baseURL, publicURL, fallbackCookie, dataDir string) *Client {
	cleanBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	cleanPub := strings.TrimRight(strings.TrimSpace(publicURL), "/")
	if cleanPub == "" && cleanBase != "" {
		cleanPub = cleanBase
	}
	var sessionFile, configFile string
	if strings.TrimSpace(dataDir) != "" {
		sessionFile = filepath.Join(dataDir, "pr-session.json")
		configFile = filepath.Join(dataDir, "pr-config.json")
	}
	c := &Client{
		enabled:        cleanBase != "",
		baseURL:        cleanBase,
		publicURL:      cleanPub,
		fallbackCookie: strings.TrimSpace(fallbackCookie),
		sessionFile:    sessionFile,
		configFile:     configFile,
		httpClient:     &http.Client{Timeout: 25 * time.Second},
	}
	c.loadFileConfig()
	return c
}

func (c *Client) loadFileConfig() {
	if c.configFile != "" {
		if raw, err := os.ReadFile(c.configFile); err == nil {
			var p persistedConfig
			if json.Unmarshal(raw, &p) == nil {
				if p.Enabled != nil {
					c.enabled = *p.Enabled
					c.baseURL = strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
					c.publicURL = strings.TrimRight(strings.TrimSpace(p.PublicURL), "/")
					if c.publicURL == "" && c.baseURL != "" {
						c.publicURL = c.baseURL
					}
				}
				if strings.Contains(p.Cookie, "prbot_sid=") {
					c.cookie = strings.TrimSpace(p.Cookie)
				}
			}
		}
	}
	if c.cookie == "" && c.sessionFile != "" {
		if raw, err := os.ReadFile(c.sessionFile); err == nil {
			var parsed struct {
				Cookie string `json:"cookie"`
			}
			if json.Unmarshal(raw, &parsed) == nil && strings.Contains(parsed.Cookie, "prbot_sid=") {
				c.cookie = strings.TrimSpace(parsed.Cookie)
			}
		}
	}
}

// SetDB attaches a PostgreSQL *db.DB backend for persistent PR Bot config and session cookie storage.
func (c *Client) SetDB(pgDB *db.DB) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pg = pgDB
	if pgDB == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var p persistedConfig
	found, err := pgDB.GetSetting(ctx, prbotSettingKey, &p)
	if err != nil {
		return err
	}
	if found {
		if p.Enabled != nil {
			c.enabled = *p.Enabled
			c.baseURL = strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
			c.publicURL = strings.TrimRight(strings.TrimSpace(p.PublicURL), "/")
			if c.publicURL == "" && c.baseURL != "" {
				c.publicURL = c.baseURL
			}
		}
		if strings.Contains(p.Cookie, "prbot_sid=") {
			c.cookie = strings.TrimSpace(p.Cookie)
		}
		return nil
	}

	if c.baseURL != "" || c.cookie != "" {
		enabled := c.enabled
		return pgDB.SetSetting(ctx, prbotSettingKey, persistedConfig{
			Enabled:   &enabled,
			BaseURL:   c.baseURL,
			PublicURL: c.publicURL,
			Cookie:    c.cookie,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		})
	}
	return nil
}

// GetConfig returns the current PR Bot integration config without exposing any session cookie.
func (c *Client) GetConfig() Config {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return Config{
		Enabled:   c.enabled,
		BaseURL:   c.baseURL,
		PublicURL: c.publicURL,
		HasCookie: c.effectiveCookieLocked() != "",
	}
}

// IsEnabled reports whether PR Bot monitoring is enabled and has a non-empty base URL.
func (c *Client) IsEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.enabled && c.baseURL != ""
}

func validateOptionalHTTPURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid URL %q (must start with http:// or https://)", raw)
	}
	return trimmed, nil
}

// UpdateConfig validates and persists PR Bot configuration to PostgreSQL (if attached) and disk fallback.
func (c *Client) UpdateConfig(cfg Config) (Config, error) {
	baseURL, err := validateOptionalHTTPURL(cfg.BaseURL)
	if err != nil {
		return Config{}, err
	}
	pubURL, err := validateOptionalHTTPURL(cfg.PublicURL)
	if err != nil {
		return Config{}, err
	}
	if cfg.Enabled && baseURL == "" {
		return Config{}, errors.New("baseUrl is required when PR Bot is enabled")
	}
	if pubURL == "" && baseURL != "" {
		pubURL = baseURL
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.enabled = cfg.Enabled
	c.baseURL = baseURL
	c.publicURL = pubURL

	if err := c.persistLocked(); err != nil {
		return Config{}, err
	}
	return Config{
		Enabled:   c.enabled,
		BaseURL:   c.baseURL,
		PublicURL: c.publicURL,
		HasCookie: c.effectiveCookieLocked() != "",
	}, nil
}

func (c *Client) persistLocked() error {
	enabled := c.enabled
	state := persistedConfig{
		Enabled:   &enabled,
		BaseURL:   c.baseURL,
		PublicURL: c.publicURL,
		Cookie:    c.cookie,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if c.pg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := c.pg.SetSetting(ctx, prbotSettingKey, state)
		cancel()
		if err != nil {
			return err
		}
	}
	if c.configFile != "" {
		if err := os.MkdirAll(filepath.Dir(c.configFile), 0o755); err != nil {
			return err
		}
		data, err := json.MarshalIndent(state, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(c.configFile, data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) effectiveCookieLocked() string {
	if strings.Contains(c.cookie, "prbot_sid=") {
		return strings.TrimSpace(c.cookie)
	}
	if c.sessionFile != "" {
		if raw, err := os.ReadFile(c.sessionFile); err == nil {
			var parsed struct {
				Cookie string `json:"cookie"`
			}
			if json.Unmarshal(raw, &parsed) == nil && strings.Contains(parsed.Cookie, "prbot_sid=") {
				return strings.TrimSpace(parsed.Cookie)
			}
		}
	}
	return c.fallbackCookie
}

func (c *Client) getCookie() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.effectiveCookieLocked()
}

func (c *Client) saveCookie(cookie string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.cookie = strings.TrimSpace(cookie)
	if err := c.persistLocked(); err != nil {
		return err
	}
	if c.sessionFile != "" {
		if err := os.MkdirAll(filepath.Dir(c.sessionFile), 0o755); err != nil {
			return err
		}
		payload, err := json.MarshalIndent(map[string]string{
			"cookie":  c.cookie,
			"savedAt": time.Now().UTC().Format(time.RFC3339Nano),
		}, "", "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(c.sessionFile, payload, 0o600)
	}
	return nil
}

func (c *Client) currentEndpoints() (enabled bool, baseURL string, publicURL string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.enabled && c.baseURL != "", c.baseURL, c.publicURL
}

func (c *Client) fetchRaw(ctx context.Context, method, endpoint string, body any, timeout time.Duration) (json.RawMessage, error) {
	enabled, baseURL, _ := c.currentEndpoints()
	if !enabled {
		return nil, ErrDisabled
	}
	cookie := c.getCookie()
	if cookie == "" {
		return nil, ErrSessionExpired
	}

	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reqBody = bytes.NewReader(b)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, method, baseURL+endpoint, reqBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cookie", cookie)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrSessionExpired
	}

	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}

	if resp.StatusCode >= 400 {
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(rawBytes, &errObj) == nil && errObj.Error != "" {
			return nil, errors.New(errObj.Error)
		}
		return nil, fmt.Errorf("PR Automation HTTP %d", resp.StatusCode)
	}

	trimmed := bytes.TrimSpace(rawBytes)
	if len(trimmed) == 0 {
		return json.RawMessage("{}"), nil
	}
	return json.RawMessage(trimmed), nil
}

func (c *Client) Login(ctx context.Context, password string) error {
	enabled, baseURL, _ := c.currentEndpoints()
	if !enabled {
		return ErrDisabled
	}
	payload, _ := json.Marshal(map[string]string{"password": password})
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, baseURL+"/api/login", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var data struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = json.Unmarshal(raw, &data)
	if resp.StatusCode >= 400 || !data.OK {
		if data.Error != "" {
			return errors.New(data.Error)
		}
		return fmt.Errorf("login failed (%d)", resp.StatusCode)
	}

	var sid string
	for _, sc := range resp.Header.Values("Set-Cookie") {
		if m := sidCookieRe.FindStringSubmatch(sc); len(m) == 2 {
			sid = m[1]
			break
		}
	}
	if sid == "" {
		return errors.New("upstream login succeeded but no prbot_sid cookie was returned")
	}

	return c.saveCookie("prbot_sid=" + sid)
}

func (c *Client) CollectSummary(ctx context.Context, forceInsights bool) domain.PrAutomationSummary {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	enabled, _, pubURL := c.currentEndpoints()
	if !enabled {
		return domain.PrAutomationSummary{
			Reachable:      false,
			SessionExpired: false,
			Error:          nil,
			BaseURL:        pubURL,
			Status:         json.RawMessage("null"),
			Insights:       json.RawMessage("null"),
			Version:        json.RawMessage("null"),
			RecentLogs:     make([]domain.PrLogEntry, 0),
			CollectedAt:    now,
		}
	}

	insightsPath := "/api/insights"
	if forceInsights {
		insightsPath = "/api/insights?force=1"
	}

	var (
		statusRaw   json.RawMessage
		insightsRaw json.RawMessage
		versionRaw  json.RawMessage
		logsRaw     json.RawMessage
		statusErr   error
		insightsErr error
	)

	var wg sync.WaitGroup
	insightsTimeout := 12 * time.Second
	if forceInsights {
		insightsTimeout = 25 * time.Second
	}
	wg.Add(4)
	go func() { defer wg.Done(); statusRaw, statusErr = c.fetchRaw(ctx, http.MethodGet, "/api/status", nil, 12*time.Second) }()
	go func() { defer wg.Done(); insightsRaw, insightsErr = c.fetchRaw(ctx, http.MethodGet, insightsPath, nil, insightsTimeout) }()
	go func() { defer wg.Done(); versionRaw, _ = c.fetchRaw(ctx, http.MethodGet, "/api/version", nil, 10*time.Second) }()
	go func() { defer wg.Done(); logsRaw, _ = c.fetchRaw(ctx, http.MethodGet, "/api/logs?limit=30", nil, 10*time.Second) }()
	wg.Wait()

	mainErr := statusErr
	if mainErr == nil {
		mainErr = insightsErr
	}
	if mainErr != nil {
		errMsg := mainErr.Error()
		return domain.PrAutomationSummary{
			Reachable:      false,
			SessionExpired: errors.Is(mainErr, ErrSessionExpired),
			Error:          &errMsg,
			BaseURL:        pubURL,
			Status:         json.RawMessage("null"),
			Insights:       json.RawMessage("null"),
			Version:        json.RawMessage("null"),
			RecentLogs:     make([]domain.PrLogEntry, 0),
			CollectedAt:    now,
		}
	}

	if len(versionRaw) == 0 {
		versionRaw = json.RawMessage("null")
	}
	recentLogs := make([]domain.PrLogEntry, 0)
	if len(logsRaw) > 0 {
		var parsed struct {
			Entries []domain.PrLogEntry `json:"entries"`
		}
		if json.Unmarshal(logsRaw, &parsed) == nil && parsed.Entries != nil {
			recentLogs = parsed.Entries
		}
	}

	return domain.PrAutomationSummary{
		Reachable:      true,
		SessionExpired: false,
		Error:          nil,
		BaseURL:        pubURL,
		Status:         statusRaw,
		Insights:       insightsRaw,
		Version:        versionRaw,
		RecentLogs:     recentLogs,
		CollectedAt:    now,
	}
}

func validAction(action string) bool {
	return action == "start" || action == "stop" || action == "restart"
}

func (c *Client) ControlBot(ctx context.Context, action, accountID string) (json.RawMessage, error) {
	if !validAction(action) {
		return nil, errors.New("invalid bot action")
	}
	body := map[string]string{}
	if accountID != "" {
		body["accountId"] = accountID
	}
	return c.fetchRaw(ctx, http.MethodPost, "/api/bot/"+action, body, 25*time.Second)
}

func (c *Client) ControlSurf(ctx context.Context, action, accountID string) (json.RawMessage, error) {
	if !validAction(action) {
		return nil, errors.New("invalid surf action")
	}
	body := map[string]string{}
	if accountID != "" {
		body["accountId"] = accountID
	}
	return c.fetchRaw(ctx, http.MethodPost, "/api/surf/"+action, body, 25*time.Second)
}

func (c *Client) GetLogs(ctx context.Context, level, query string, limit int) (json.RawMessage, error) {
	if limit <= 0 {
		limit = 80
	}
	if limit < 10 {
		limit = 10
	}
	if limit > 200 {
		limit = 200
	}
	q := url.Values{}
	if level != "" && level != "ALL" {
		q.Set("level", level)
	}
	if query != "" {
		q.Set("q", query)
	}
	q.Set("limit", strconv.Itoa(limit))
	return c.fetchRaw(ctx, http.MethodGet, "/api/logs?"+q.Encode(), nil, 12*time.Second)
}
