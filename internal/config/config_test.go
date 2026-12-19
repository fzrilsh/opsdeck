package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func init() {
	if os.Getenv("GO_WANT_DOCKER_HELPER") == "1" {
		fmt.Println(os.Getenv("FAKE_DOCKER_HOST"))
		os.Exit(0)
	}
}

func TestLoadServerConfigDefaultsAndOverrides(t *testing.T) {
	t.Setenv("PR_AUTOMATION_BASE_URL", "")
	t.Setenv("PR_AUTOMATION_PUBLIC_URL", "")
	t.Setenv("DATABASE_URL", "postgres://opsdeck:pw@localhost:5432/opsdeck")
	t.Setenv("HUB_DEVICE_ID", "My Hub 01")
	t.Setenv("HUB_DEVICE_LABEL", "Primary Hub")
	t.Setenv("OPSDECK_AGENT_BIN_DIR", "/custom/agents")
	t.Setenv("OPSDECK_PUBLIC_URL", "https://ops.example.com/")

	cfg := LoadServerConfig()
	if cfg.PrAutomationBaseURL != "" {
		t.Fatalf("expected empty default PrAutomationBaseURL, got %q", cfg.PrAutomationBaseURL)
	}
	if cfg.PrAutomationPubURL != "" {
		t.Fatalf("expected empty default PrAutomationPubURL, got %q", cfg.PrAutomationPubURL)
	}
	if cfg.DatabaseURL != "postgres://opsdeck:pw@localhost:5432/opsdeck" {
		t.Fatalf("unexpected DatabaseURL: %q", cfg.DatabaseURL)
	}
	if cfg.HubDeviceID != "my-hub-01" {
		t.Fatalf("expected sanitized HubDeviceID 'my-hub-01', got %q", cfg.HubDeviceID)
	}
	if cfg.HubDeviceLabel != "Primary Hub" {
		t.Fatalf("unexpected HubDeviceLabel: %q", cfg.HubDeviceLabel)
	}
	if cfg.AgentBinDir != "/custom/agents" {
		t.Fatalf("unexpected AgentBinDir: %q", cfg.AgentBinDir)
	}
	if cfg.PublicBaseURL != "https://ops.example.com" {
		t.Fatalf("expected trimmed PublicBaseURL, got %q", cfg.PublicBaseURL)
	}
}

func TestHubDeviceIDFallbackToServerAliasAndLabel(t *testing.T) {
	t.Setenv("HUB_DEVICE_ID", "")
	t.Setenv("SERVER_ALIAS", "prod-vps")
	t.Setenv("HUB_DEVICE_LABEL", "")

	cfg := LoadServerConfig()
	if cfg.HubDeviceID != "prod-vps" {
		t.Fatalf("expected HubDeviceID 'prod-vps', got %q", cfg.HubDeviceID)
	}
	if cfg.HubDeviceLabel != "prod-vps" {
		t.Fatalf("expected HubDeviceLabel to default to HubDeviceID, got %q", cfg.HubDeviceLabel)
	}
}

func TestLoadAgentConfigDockerHostEnvPrecedence(t *testing.T) {
	t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:2375")
	cfg := LoadAgentConfig()
	if cfg.DockerHost != "tcp://127.0.0.1:2375" {
		t.Fatalf("expected DOCKER_HOST env override, got %q", cfg.DockerHost)
	}
}

func TestResolveDefaultDockerHostInspectAndValidation(t *testing.T) {
	tmpDir := t.TempDir()
	validSock := filepath.Join(tmpDir, "ctx.sock")
	if err := os.WriteFile(validSock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	fallbackSock := filepath.Join(tmpDir, "fallback.sock")
	if err := os.WriteFile(fallbackSock, nil, 0600); err != nil {
		t.Fatal(err)
	}

	// Valid unix:// socket from docker context inspect wins over fallback candidates.
	got := resolveDefaultDockerHostWith(
		func(context.Context) string { return "unix://" + validSock },
		[]string{fallbackSock},
	)
	if got != "unix://"+validSock {
		t.Fatalf("expected context unix socket %q, got %q", "unix://"+validSock, got)
	}

	// Valid tcp:// and npipe:// endpoints are accepted without os.Stat.
	for _, ep := range []string{"tcp://10.0.0.5:2376", "npipe:////./pipe/docker_engine"} {
		got := resolveDefaultDockerHostWith(func(context.Context) string { return ep }, []string{fallbackSock})
		if got != ep {
			t.Fatalf("expected endpoint %q, got %q", ep, got)
		}
	}

	// Missing unix:// socket or invalid output falls back to candidate probing.
	for _, bad := range []string{
		"unix://" + filepath.Join(tmpDir, "missing.sock"),
		"http://localhost:2375",
		"<no value>",
		"",
	} {
		got := resolveDefaultDockerHostWith(func(context.Context) string { return bad }, []string{fallbackSock})
		if got != "unix://"+fallbackSock {
			t.Fatalf("expected fallback %q for invalid inspect output %q, got %q", "unix://"+fallbackSock, bad, got)
		}
	}
}

func TestResolveDefaultDockerHostProbeOrderAndFinalFallback(t *testing.T) {
	tmpHome := t.TempDir()
	varSock := filepath.Join(t.TempDir(), "var-docker.sock")
	orbSock := filepath.Join(tmpHome, ".orbstack", "run", "docker.sock")
	desktopSock := filepath.Join(tmpHome, ".docker", "run", "docker.sock")
	rdSock := filepath.Join(tmpHome, ".rd", "docker.sock")
	colimaSock := filepath.Join(tmpHome, ".colima", "default", "docker.sock")

	// Verify candidate order matches requirement:
	// /var/run/docker.sock -> ~/.orbstack/run/docker.sock -> ~/.docker/run/docker.sock -> ~/.rd/docker.sock -> ~/.colima/default/docker.sock
	expectedOrder := []string{
		"/var/run/docker.sock",
		orbSock,
		desktopSock,
		rdSock,
		colimaSock,
	}
	gotOrder := defaultDockerSocketCandidates(tmpHome)
	if len(gotOrder) != len(expectedOrder) {
		t.Fatalf("expected %d candidates, got %d (%v)", len(expectedOrder), len(gotOrder), gotOrder)
	}
	for i := range expectedOrder {
		if gotOrder[i] != expectedOrder[i] {
			t.Fatalf("candidate[%d]: expected %q, got %q", i, expectedOrder[i], gotOrder[i])
		}
	}

	// Create candidates in reverse order and check precedence step by step.
	mk := func(p string) {
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	candidates := []string{varSock, orbSock, desktopSock, rdSock, colimaSock}

	// None exist -> final fallback
	if got := resolveDefaultDockerHostWith(nil, candidates); got != "unix:///var/run/docker.sock" {
		t.Fatalf("expected final fallback unix:///var/run/docker.sock, got %q", got)
	}

	mk(colimaSock)
	if got := resolveDefaultDockerHostWith(nil, candidates); got != "unix://"+colimaSock {
		t.Fatalf("expected colima socket, got %q", got)
	}

	mk(rdSock)
	if got := resolveDefaultDockerHostWith(nil, candidates); got != "unix://"+rdSock {
		t.Fatalf("expected rancher desktop socket over colima, got %q", got)
	}

	mk(desktopSock)
	if got := resolveDefaultDockerHostWith(nil, candidates); got != "unix://"+desktopSock {
		t.Fatalf("expected docker desktop socket over rd, got %q", got)
	}

	mk(orbSock)
	if got := resolveDefaultDockerHostWith(nil, candidates); got != "unix://"+orbSock {
		t.Fatalf("expected orbstack socket over docker desktop, got %q", got)
	}

	mk(varSock)
	if got := resolveDefaultDockerHostWith(nil, candidates); got != "unix://"+varSock {
		t.Fatalf("expected /var/run/docker.sock candidate first, got %q", got)
	}
}

func TestInspectDockerContextHostCommand(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	sock := filepath.Join(t.TempDir(), "fake.sock")
	if err := os.WriteFile(sock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(binDir, "docker")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GO_WANT_DOCKER_HELPER", "1")
	t.Setenv("FAKE_DOCKER_HOST", "unix://"+sock)

	cfg := LoadAgentConfig()
	if cfg.DockerHost != "unix://"+sock {
		t.Fatalf("expected LoadAgentConfig to pick fake docker context endpoint %q, got %q", "unix://"+sock, cfg.DockerHost)
	}
}
