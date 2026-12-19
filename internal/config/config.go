package config

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type ServerConfig struct {
	Port                  int
	Host                  string
	Mode                  string
	Pin                   string
	SessionSecret         string
	AgentSecret           string
	DatabaseURL           string
	HubDeviceID           string
	HubDeviceLabel        string
	AgentBinDir           string
	PublicBaseURL         string
	DataDir               string
	ClientDistDir         string
	ServerDockerHost      string
	ServerAlias           string
	SSHHost               string
	SSHPort               int
	SSHUser               string
	SSHKeyPath            string
	SSHConnectHost        string
	GitHubAccount         string
	GitHubToken           string
	PrAutomationBaseURL   string
	PrAutomationPubURL    string
	PrAutomationCookie    string
	VapidSubject          string
	SyncPortfolioDir      string
	SyncWhanjirDir        string
	SyncPrSocialDir       string
	SyncInfraDir          string
	SyncPostgresContainer string
	SyncPostgresUser      string
	SyncPostgresDBs       string
	BackupExtraDirs       string
}

type AgentConfig struct {
	HubWSURL     string
	AgentSecret  string
	DockerHost   string
	TailscaleBin string
	TTSEnabled   bool
	TTSConfig    string
	TTSVoice     string
	TTSSteps     int
	UVBin        string
	VNCAddr      string
}

// LoadDotEnv loads KEY=VALUE pairs from filePath into process env without overriding existing vars.
func LoadDotEnv(filePath string) {
	f, err := os.Open(filePath)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if len(val) >= 2 {
			if (val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'') {
				val = val[1 : len(val)-1]
			}
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func resolveClientDistDir() string {
	if explicit := strings.TrimSpace(os.Getenv("CLIENT_DIST_DIR")); explicit != "" {
		return explicit
	}
	for _, candidate := range []string{"web/dist", "dist/client"} {
		if info, err := os.Stat(filepath.Join(candidate, "index.html")); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return "web/dist"
}

func resolveDefaultAgentBinDir() string {
	if explicit := strings.TrimSpace(os.Getenv("OPSDECK_AGENT_BIN_DIR")); explicit != "" {
		return explicit
	}
	for _, candidate := range []string{"/app/agents", "bin/agents"} {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
	}
	return "bin/agents"
}

// SanitizeDeviceSlug normalizes a device identifier or hostname into a lowercase URL-safe slug.
func SanitizeDeviceSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	lastDash := false
	for _, r := range s {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if isAlnum || r == '_' {
			b.WriteRune(r)
			lastDash = false
		} else if r == '-' || r == '.' || r == ' ' {
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-_")
	if len(out) > 64 {
		out = strings.Trim(out[:64], "-_")
	}
	return out
}

func resolveHubDeviceID() string {
	if id := SanitizeDeviceSlug(os.Getenv("HUB_DEVICE_ID")); id != "" {
		return id
	}
	if alias := SanitizeDeviceSlug(os.Getenv("SERVER_ALIAS")); alias != "" {
		return alias
	}
	if host, err := os.Hostname(); err == nil {
		short := strings.Split(strings.TrimSpace(host), ".")[0]
		if slug := SanitizeDeviceSlug(short); slug != "" {
			return slug
		}
		if slug := SanitizeDeviceSlug(host); slug != "" {
			return slug
		}
	}
	return "neolite"
}

func LoadServerConfig() ServerConfig {
	LoadDotEnv(".env")
	cwd, _ := os.Getwd()
	dataDir := envOr("OPSDECK_DATA_DIR", filepath.Join(cwd, "data"))
	baseURL := strings.TrimRight(envOr("PR_AUTOMATION_BASE_URL", ""), "/")
	pubURL := strings.TrimRight(envOr("PR_AUTOMATION_PUBLIC_URL", baseURL), "/")
	sshHost := envOr("SSH_HOST", "")
	hubDeviceID := resolveHubDeviceID()
	hubDeviceLabel := envOr("HUB_DEVICE_LABEL", hubDeviceID)

	return ServerConfig{
		Port:                  envInt("PORT", 8000),
		Host:                  envOr("HOST", "0.0.0.0"),
		Mode:                  envOr("OPSDECK_MODE", "server"),
		Pin:                   strings.TrimSpace(os.Getenv("OPSDECK_PIN")),
		SessionSecret:         envOr("OPSDECK_SESSION_SECRET", "opsdeck-fallback-secret"),
		AgentSecret:           strings.TrimSpace(os.Getenv("OPSDECK_AGENT_SECRET")),
		DatabaseURL:           strings.TrimSpace(os.Getenv("DATABASE_URL")),
		HubDeviceID:           hubDeviceID,
		HubDeviceLabel:        hubDeviceLabel,
		AgentBinDir:           resolveDefaultAgentBinDir(),
		PublicBaseURL:         strings.TrimRight(strings.TrimSpace(os.Getenv("OPSDECK_PUBLIC_URL")), "/"),
		DataDir:               dataDir,
		ClientDistDir:         resolveClientDistDir(),
		ServerDockerHost:      envOr("SERVER_DOCKER_HOST", "unix:///var/run/docker.sock"),
		ServerAlias:           envOr("SERVER_ALIAS", "neolite"),
		SSHHost:               sshHost,
		SSHPort:               envInt("SSH_PORT", 2222),
		SSHUser:               envOr("SSH_USER", "deploy"),
		SSHKeyPath:            envOr("SSH_KEY_PATH", "/app/ssh/id_ed25519"),
		SSHConnectHost:        envOr("SSH_CONNECT_HOST", sshHost),
		GitHubAccount:         envOr("GITHUB_ACCOUNT", ""),
		GitHubToken:           strings.TrimSpace(os.Getenv("GITHUB_TOKEN")),
		PrAutomationBaseURL:   baseURL,
		PrAutomationPubURL:    pubURL,
		PrAutomationCookie:    strings.TrimSpace(os.Getenv("PR_AUTOMATION_COOKIE")),
		VapidSubject:          envOr("VAPID_SUBJECT", "mailto:admin@example.com"),
		SyncPortfolioDir:      strings.TrimSpace(os.Getenv("OPSDECK_SYNC_PORTFOLIO_DIR")),
		SyncWhanjirDir:        strings.TrimSpace(os.Getenv("OPSDECK_SYNC_WHANJIR_DIR")),
		SyncPrSocialDir:       strings.TrimSpace(os.Getenv("OPSDECK_SYNC_PRSOCIAL_DIR")),
		SyncInfraDir:          strings.TrimSpace(os.Getenv("OPSDECK_SYNC_INFRA_DIR")),
		SyncPostgresContainer: envOr("OPSDECK_SYNC_PG_CONTAINER", "infra-postgres-1"),
		SyncPostgresUser:      strings.TrimSpace(os.Getenv("OPSDECK_SYNC_PG_USER")),
		SyncPostgresDBs:       strings.TrimSpace(os.Getenv("OPSDECK_SYNC_PG_DBS")),
		BackupExtraDirs:       strings.TrimSpace(os.Getenv("BACKUP_EXTRA_DIRS")),
	}
}

func envBool(key string, fallback bool) bool {
	if v := strings.TrimSpace(strings.ToLower(os.Getenv(key))); v != "" {
		switch v {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	return fallback
}

func resolveDefaultTTSVoice() string {
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "opsdeck", "voice.wav")
}

func inspectDockerContextHost(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func isValidDockerEndpoint(endpoint string) bool {
	if endpoint == "" || strings.ContainsAny(endpoint, " \t\r\n") {
		return false
	}
	switch {
	case strings.HasPrefix(endpoint, "unix://"):
		sockPath := strings.TrimPrefix(endpoint, "unix://")
		if sockPath == "" {
			return false
		}
		info, err := os.Stat(sockPath)
		return err == nil && !info.IsDir()
	case strings.HasPrefix(endpoint, "npipe://"):
		return strings.TrimPrefix(endpoint, "npipe://") != ""
	case strings.HasPrefix(endpoint, "tcp://"):
		return strings.TrimPrefix(endpoint, "tcp://") != ""
	default:
		return false
	}
}

func defaultDockerSocketCandidates(home string) []string {
	candidates := []string{"/var/run/docker.sock"}
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".orbstack", "run", "docker.sock"),
			filepath.Join(home, ".docker", "run", "docker.sock"),
			filepath.Join(home, ".rd", "docker.sock"),
			filepath.Join(home, ".colima", "default", "docker.sock"),
		)
	}
	return candidates
}

func resolveDefaultDockerHostWith(inspectFn func(context.Context) string, candidates []string) string {
	if inspectFn != nil {
		if endpoint := strings.TrimSpace(inspectFn(context.Background())); isValidDockerEndpoint(endpoint) {
			return endpoint
		}
	}
	for _, sockPath := range candidates {
		if info, err := os.Stat(sockPath); err == nil && !info.IsDir() {
			return "unix://" + sockPath
		}
	}
	return "unix:///var/run/docker.sock"
}

func resolveDefaultDockerHost() string {
	home, _ := os.UserHomeDir()
	return resolveDefaultDockerHostWith(inspectDockerContextHost, defaultDockerSocketCandidates(home))
}

func resolveDefaultUVBin() string {
	home, _ := os.UserHomeDir()
	if home != "" {
		return filepath.Join(home, ".local", "bin", "uv")
	}
	return "uv"
}

func LoadAgentConfig() AgentConfig {
	LoadDotEnv(".env.agent")
	dockerHost := strings.TrimSpace(os.Getenv("DOCKER_HOST"))
	if dockerHost == "" {
		dockerHost = resolveDefaultDockerHost()
	}
	return AgentConfig{
		HubWSURL:     envOr("OPSDECK_HUB_WS_URL", "ws://localhost:8000/api/agent/ws"),
		AgentSecret:  strings.TrimSpace(os.Getenv("OPSDECK_AGENT_SECRET")),
		DockerHost:   dockerHost,
		TailscaleBin: envOr("TAILSCALE_BIN", "tailscale"),
		TTSEnabled:   envBool("OPSDECK_TTS_ENABLED", true),
		TTSConfig:    envOr("TTS_CONFIG", "hf://anak10thn/pocket-tts-indonesian/indonesian_6l.yaml"),
		TTSVoice:     envOr("TTS_VOICE", resolveDefaultTTSVoice()),
		TTSSteps:     envInt("TTS_STEPS", 1),
		UVBin:        envOr("UV_BIN", resolveDefaultUVBin()),
		VNCAddr:      envOr("OPSDECK_VNC_ADDR", "127.0.0.1:5900"),
	}
}
