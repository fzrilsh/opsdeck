package prbot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestClientDisabledReturnsCleanSummaryWithoutNetworkCall(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	// Empty baseURL -> disabled out of the box
	c := NewClient("", "", "", t.TempDir())
	if c.IsEnabled() {
		t.Fatal("expected empty baseURL client to be disabled")
	}
	sum := c.CollectSummary(context.Background(), false)
	if sum.Reachable || sum.SessionExpired || sum.Error != nil {
		t.Fatalf("expected clean disabled summary with nil error, got %+v", sum)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 network hits when disabled, got %d", hits.Load())
	}

	// Configured URL but Enabled: false -> still makes 0 network calls
	dataDir := t.TempDir()
	c2 := NewClient(srv.URL, srv.URL, "prbot_sid=abc", dataDir)
	if !c2.IsEnabled() {
		t.Fatal("expected client with baseURL to start enabled")
	}
	cfg, err := c2.UpdateConfig(Config{Enabled: false, BaseURL: srv.URL, PublicURL: srv.URL})
	if err != nil {
		t.Fatalf("UpdateConfig disable failed: %v", err)
	}
	if cfg.Enabled || c2.IsEnabled() {
		t.Fatal("expected client to be disabled after UpdateConfig")
	}
	sum2 := c2.CollectSummary(context.Background(), false)
	if sum2.Error != nil || sum2.Reachable {
		t.Fatalf("expected clean disabled summary, got %+v", sum2)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 network hits when explicitly disabled, got %d", hits.Load())
	}
}

func TestConfigValidationPersistenceAndLoginSummary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/login":
			http.SetCookie(w, &http.Cookie{Name: "prbot_sid", Value: "test_sid_999"})
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/status":
			_, _ = w.Write([]byte(`{"bot":{"running":true}}`))
		case "/api/insights":
			_, _ = w.Write([]byte(`{"summary":"ok"}`))
		case "/api/version":
			_, _ = w.Write([]byte(`{"version":"1.0.0"}`))
		case "/api/logs":
			_, _ = w.Write([]byte(`{"entries":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	c := NewClient("", "", "", dataDir)

	// Invalid config: enabled with empty URL
	if _, err := c.UpdateConfig(Config{Enabled: true, BaseURL: ""}); err == nil {
		t.Fatal("expected error enabling PR Bot without baseUrl")
	}
	// Invalid URL scheme
	if _, err := c.UpdateConfig(Config{Enabled: true, BaseURL: "ftp://bad.example.com"}); err == nil {
		t.Fatal("expected error for non-http URL")
	}

	cfg, err := c.UpdateConfig(Config{Enabled: true, BaseURL: srv.URL + "/"})
	if err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}
	if !cfg.Enabled || cfg.BaseURL != srv.URL || cfg.PublicURL != srv.URL || cfg.HasCookie {
		t.Fatalf("unexpected updated config: %+v", cfg)
	}

	if err := c.Login(context.Background(), "secret-pw"); err != nil {
		t.Fatalf("Login failed: %v", err)
	}
	if !c.GetConfig().HasCookie {
		t.Fatal("expected HasCookie=true after login")
	}

	sum := c.CollectSummary(context.Background(), false)
	if !sum.Reachable || sum.Error != nil || sum.BaseURL != srv.URL {
		t.Fatalf("expected reachable summary, got %+v", sum)
	}

	// Simulate restart from disk fallback
	restarted := NewClient("", "", "", dataDir)
	rcfg := restarted.GetConfig()
	if !rcfg.Enabled || rcfg.BaseURL != srv.URL || !rcfg.HasCookie {
		t.Fatalf("expected persisted config + cookie on restart, got %+v", rcfg)
	}
}
