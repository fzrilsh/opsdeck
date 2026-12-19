package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"opsdeck/internal/devices"
)

var (
	safeEnrollTokenRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,128}$`)
	safeHostHeaderRe  = regexp.MustCompile(`^[a-zA-Z0-9._:\[\]-]+$`)
)

func sanitizeRequestHost(raw string) string {
	candidate := strings.TrimSpace(strings.Split(raw, ",")[0])
	if candidate == "" || !safeHostHeaderRe.MatchString(candidate) {
		return ""
	}
	return candidate
}

func (s *Server) requestBaseURL(r *http.Request) string {
	if pub := strings.TrimRight(strings.TrimSpace(s.cfg.PublicBaseURL), "/"); pub != "" {
		if !strings.ContainsAny(pub, "'\"`\r\n\x00") {
			return pub
		}
	}
	if r == nil {
		return "http://localhost:8000"
	}
	proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if proto != "" {
		proto = strings.ToLower(strings.TrimSpace(strings.Split(proto, ",")[0]))
	}
	if proto != "https" && proto != "http" {
		if r.TLS != nil {
			proto = "https"
		} else {
			proto = "http"
		}
	}
	host := sanitizeRequestHost(r.Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = sanitizeRequestHost(r.Host)
	}
	if host == "" {
		host = "localhost:8000"
	}
	return proto + "://" + host
}

func hubWSURLFromBase(baseURL string) string {
	clean := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasPrefix(clean, "https://") {
		return "wss://" + strings.TrimPrefix(clean, "https://") + "/api/agent/ws"
	}
	if strings.HasPrefix(clean, "http://") {
		return "ws://" + strings.TrimPrefix(clean, "http://") + "/api/agent/ws"
	}
	return "wss://" + clean + "/api/agent/ws"
}

func buildInstallSnippets(origin, enrollToken string) map[string]string {
	cleanOrigin := strings.TrimRight(strings.TrimSpace(origin), "/")
	return map[string]string{
		"windowsPowershell":    fmt.Sprintf(`irm '%s/install/win?token=%s' | iex`, cleanOrigin, enrollToken),
		"windowsPowershellVnc": fmt.Sprintf(`$env:OPSDECK_WITH_VNC='1'; irm '%s/install/win?token=%s&vnc=1' | iex`, cleanOrigin, enrollToken),
		"unixShell":            fmt.Sprintf(`curl -fsSL '%s/install/unix?token=%s' | sh`, cleanOrigin, enrollToken),
	}
}

func (s *Server) recordEnrollmentToken(tok devices.EnrollmentToken) {
	hash := devices.HashToken(tok.Token)
	if hash == "" {
		return
	}
	s.enrollMu.Lock()
	if s.issuedEnroll == nil {
		s.issuedEnroll = make(map[string]time.Time)
	}
	now := time.Now().UTC()
	for k, exp := range s.issuedEnroll {
		if now.After(exp) {
			delete(s.issuedEnroll, k)
		}
	}
	s.issuedEnroll[hash] = tok.ExpiresAt
	s.enrollMu.Unlock()
}

func (s *Server) consumeEnrollmentTokenCache(raw string) {
	hash := devices.HashToken(raw)
	if hash == "" {
		return
	}
	s.enrollMu.Lock()
	delete(s.issuedEnroll, hash)
	s.enrollMu.Unlock()
}

func (s *Server) validateEnrollmentToken(ctx context.Context, rawToken string) error {
	trimmed := strings.TrimSpace(rawToken)
	if !safeEnrollTokenRe.MatchString(trimmed) {
		return devices.ErrInvalidToken
	}
	hash := devices.HashToken(trimmed)
	if hash == "" {
		return devices.ErrInvalidToken
	}

	s.devMu.Lock()
	pgDB := s.pgDB
	s.devMu.Unlock()

	if pgDB != nil && pgDB.Pool() != nil {
		var expiresAt time.Time
		var usedAt *time.Time
		var enabled bool
		err := pgDB.Pool().QueryRow(
			ctx,
			`SELECT e.expires_at, e.used_at, d.enabled
			 FROM device_enrollment_tokens e
			 JOIN devices d ON d.id = e.device_id
			 WHERE e.token_hash = $1`,
			hash,
		).Scan(&expiresAt, &usedAt, &enabled)
		if errors.Is(err, pgx.ErrNoRows) {
			return devices.ErrInvalidToken
		}
		if err != nil {
			return err
		}
		if !enabled {
			return devices.ErrDeviceDisabled
		}
		if usedAt != nil {
			return devices.ErrEnrollmentUsed
		}
		if time.Now().UTC().After(expiresAt) {
			return devices.ErrEnrollmentExpired
		}
		return nil
	}

	s.enrollMu.RLock()
	exp, ok := s.issuedEnroll[hash]
	s.enrollMu.RUnlock()
	if !ok {
		return devices.ErrInvalidToken
	}
	if time.Now().UTC().After(exp) {
		return devices.ErrEnrollmentExpired
	}
	return nil
}

func writeEnrollmentTokenError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, devices.ErrInvalidToken):
		writeErr(w, http.StatusUnauthorized, "Invalid enrollment token.")
	case errors.Is(err, devices.ErrEnrollmentExpired):
		writeErr(w, http.StatusGone, "Enrollment token has expired.")
	case errors.Is(err, devices.ErrEnrollmentUsed):
		writeErr(w, http.StatusConflict, "Enrollment token has already been used.")
	case errors.Is(err, devices.ErrDeviceDisabled):
		writeErr(w, http.StatusForbidden, "Device is disabled.")
	case errors.Is(err, devices.ErrDeviceNotFound):
		writeErr(w, http.StatusNotFound, "Device not found.")
	default:
		writeErr(w, http.StatusInternalServerError, err.Error())
	}
}

func (s *Server) handleInstallWindows(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		writeErr(w, http.StatusBadRequest, "Missing enrollment token.")
		return
	}
	if err := s.validateEnrollmentToken(r.Context(), token); err != nil {
		writeEnrollmentTokenError(w, err)
		return
	}

	origin := s.requestBaseURL(r)
	vncQuery := strings.TrimSpace(r.URL.Query().Get("vnc"))
	withVNCDefault := "0"
	if vncQuery == "1" || strings.EqualFold(vncQuery, "true") {
		withVNCDefault = "1"
	}

	script := fmt.Sprintf(`$ErrorActionPreference = 'Stop'
$Origin = '%s'
$Token = '%s'
$WithVNC = ($env:OPSDECK_WITH_VNC -eq '1') -or ('%s' -eq '1')

$archRaw = ($env:PROCESSOR_ARCHITECTURE + '').ToUpperInvariant()
$arch = 'amd64'
if ($archRaw -eq 'ARM64') { $arch = 'arm64' }

$installDir = Join-Path $env:LOCALAPPDATA 'opsdeck-agent'
New-Item -ItemType Directory -Force -Path $installDir | Out-Null
$exePath = Join-Path $installDir 'opsdeck-agent.exe'

Get-Process -Name 'opsdeck-agent' -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
Start-Sleep -Milliseconds 300

$downloadUrl = "$Origin/downloads/agent/windows/${arch}?token=$Token"
Write-Host "[opsdeck] Downloading opsdeck-agent ($arch)..."
Invoke-WebRequest -UseBasicParsing -Uri $downloadUrl -OutFile $exePath

Write-Host "[opsdeck] Enrolling device with $Origin..."
& $exePath --enroll $Origin --token $Token
if ($LASTEXITCODE -ne 0) {
  throw "opsdeck-agent enrollment failed with exit code $LASTEXITCODE"
}

if ($WithVNC) {
  Write-Host "[opsdeck] Installing TightVNC via winget and configuring loopback-only port 5900..."
  winget install --id GlavSoft.TightVNC -e --accept-package-agreements --accept-source-agreements
  $regPath = 'HKLM:\SOFTWARE\TightVNC\Server'
  if (-not (Test-Path $regPath)) {
    New-Item -Path $regPath -Force | Out-Null
  }
  Set-ItemProperty -Path $regPath -Name 'AllowLoopback' -Type DWord -Value 1
  Set-ItemProperty -Path $regPath -Name 'LoopbackOnly' -Type DWord -Value 1
  Set-ItemProperty -Path $regPath -Name 'RfbPort' -Type DWord -Value 5900
  if (-not (Get-ItemProperty -Path $regPath -Name 'Password' -ErrorAction SilentlyContinue)) {
    Set-ItemProperty -Path $regPath -Name 'UseVncAuthentication' -Type DWord -Value 0
  }
  if (Get-Service -Name 'tvnserver' -ErrorAction SilentlyContinue) {
    Restart-Service -Name 'tvnserver' -Force
  }
  for ($i = 0; $i -lt 10; $i++) {
    try {
      $probe = New-Object System.Net.Sockets.TcpClient
      $ar = $probe.BeginConnect('127.0.0.1', 5900, $null, $null)
      if ($ar.AsyncWaitHandle.WaitOne(500, $false) -and $probe.Connected) {
        $probe.EndConnect($ar)
        $probe.Close()
        break
      }
      $probe.Close()
    } catch {}
    Start-Sleep -Milliseconds 500
  }
}

$taskName = 'OpsDeckAgent'
$currentUser = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
$action = New-ScheduledTaskAction -Execute $exePath -WorkingDirectory $installDir
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $currentUser
$isAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
$runLevel = if ($isAdmin) { 'Highest' } else { 'Limited' }
$principal = New-ScheduledTaskPrincipal -UserId $currentUser -LogonType Interactive -RunLevel $runLevel
$settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1) -ExecutionTimeLimit (New-TimeSpan -Days 365)

Register-ScheduledTask -TaskName $taskName -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
Start-ScheduledTask -TaskName $taskName
Write-Host "[opsdeck] Scheduled task '$taskName' registered (AtLogOn, interactive session, $runLevel) and started."

Start-Sleep -Seconds 1
try {
  $tcp = New-Object System.Net.Sockets.TcpClient
  $ar = $tcp.BeginConnect('127.0.0.1', 5900, $null, $null)
  $ok = $ar.AsyncWaitHandle.WaitOne(800, $false)
  if ($ok -and $tcp.Connected) {
    $tcp.EndConnect($ar)
    Write-Host "[opsdeck] Local VNC port 127.0.0.1:5900 is reachable (Remote Desktop ready)."
  } else {
    Write-Host "[opsdeck] Local VNC port 127.0.0.1:5900 is not listening (Remote Desktop disabled)."
  }
  $tcp.Close()
} catch {
  Write-Host "[opsdeck] Local VNC port 127.0.0.1:5900 is not listening (Remote Desktop disabled)."
}

Write-Host "[opsdeck] Setup complete!"
`, origin, token, withVNCDefault)

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(script))
}

func (s *Server) handleInstallUnix(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		writeErr(w, http.StatusBadRequest, "Missing enrollment token.")
		return
	}
	if err := s.validateEnrollmentToken(r.Context(), token); err != nil {
		writeEnrollmentTokenError(w, err)
		return
	}

	origin := s.requestBaseURL(r)
	script := fmt.Sprintf(`#!/bin/sh
set -eu

ORIGIN='%s'
TOKEN='%s'

OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH_RAW=$(uname -m)
case "$ARCH_RAW" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *)
    echo "Unsupported architecture: $ARCH_RAW" >&2
    exit 1
    ;;
esac

case "$OS" in
  linux|darwin) ;;
  *)
    echo "Unsupported OS: $OS" >&2
    exit 1
    ;;
esac

BIN_DIR="$HOME/.local/bin"
BIN_PATH="$BIN_DIR/opsdeck-agent"
mkdir -p "$BIN_DIR"

TMP_PATH="${BIN_PATH}.tmp.$$"
echo "[opsdeck] Downloading opsdeck-agent (${OS}/${ARCH})..."
curl -fsSL "${ORIGIN}/downloads/agent/${OS}/${ARCH}?token=${TOKEN}" -o "$TMP_PATH"
chmod +x "$TMP_PATH"
mv -f "$TMP_PATH" "$BIN_PATH"

if [ "$OS" = "darwin" ]; then
  xattr -d com.apple.quarantine "$BIN_PATH" 2>/dev/null || true
fi

echo "[opsdeck] Enrolling device with ${ORIGIN}..."
"$BIN_PATH" --enroll "$ORIGIN" --token "$TOKEN"

if [ "$OS" = "linux" ]; then
  UNIT_DIR="$HOME/.config/systemd/user"
  UNIT_PATH="$UNIT_DIR/opsdeck-agent.service"
  mkdir -p "$UNIT_DIR"
  cat > "$UNIT_PATH" <<EOF
[Unit]
Description=OpsDeck Agent
After=network-online.target

[Service]
ExecStart=${BIN_PATH}
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
EOF
  if command -v systemctl >/dev/null 2>&1 && systemctl --user status >/dev/null 2>&1; then
    systemctl --user daemon-reload
    systemctl --user enable --now opsdeck-agent.service
    echo "[opsdeck] systemd user service opsdeck-agent.service enabled and started."
  else
    nohup "$BIN_PATH" >/tmp/opsdeck-agent.log 2>&1 &
    echo "[opsdeck] Started opsdeck-agent in background (log: /tmp/opsdeck-agent.log)."
  fi
elif [ "$OS" = "darwin" ]; then
  PLIST_DIR="$HOME/Library/LaunchAgents"
  PLIST_PATH="$PLIST_DIR/dev.opsdeck.agent.plist"
  mkdir -p "$PLIST_DIR" "$HOME/Library/Logs"
  cat > "$PLIST_PATH" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>dev.opsdeck.agent</string>
  <key>ProgramArguments</key>
  <array>
    <string>${BIN_PATH}</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>${HOME}/Library/Logs/opsdeck-agent.log</string>
  <key>StandardErrorPath</key>
  <string>${HOME}/Library/Logs/opsdeck-agent.err.log</string>
</dict>
</plist>
EOF
  UID_NUM=$(id -u)
  launchctl bootout "gui/${UID_NUM}/dev.opsdeck.agent" 2>/dev/null || true
  launchctl bootstrap "gui/${UID_NUM}" "$PLIST_PATH"
  launchctl kickstart -k "gui/${UID_NUM}/dev.opsdeck.agent"
  echo "[opsdeck] LaunchAgent dev.opsdeck.agent installed and started."
fi

echo "[opsdeck] Setup complete!"
`, origin, token)

	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(script))
}

func resolveAgentBinaryFilename(osName, arch string) (string, string, bool) {
	switch osName {
	case "windows":
		switch arch {
		case "amd64":
			return "opsdeck-agent-windows-amd64.exe", "", true
		case "arm64":
			return "opsdeck-agent-windows-arm64.exe", "opsdeck-agent-windows-amd64.exe", true
		}
	case "linux":
		switch arch {
		case "amd64":
			return "opsdeck-agent-linux-amd64", "", true
		case "arm64":
			return "opsdeck-agent-linux-arm64", "", true
		}
	case "darwin":
		if arch == "arm64" {
			return "opsdeck-agent-darwin-arm64", "", true
		}
	}
	return "", "", false
}

func (s *Server) handleDownloadAgentBinary(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		writeErr(w, http.StatusBadRequest, "Missing enrollment token.")
		return
	}
	if err := s.validateEnrollmentToken(r.Context(), token); err != nil {
		writeEnrollmentTokenError(w, err)
		return
	}

	osName := strings.ToLower(strings.TrimSpace(r.PathValue("os")))
	arch := strings.ToLower(strings.TrimSpace(r.PathValue("arch")))
	primary, fallback, ok := resolveAgentBinaryFilename(osName, arch)
	if !ok {
		writeErr(w, http.StatusBadRequest, "Unsupported OS or architecture.")
		return
	}

	binDir := strings.TrimSpace(s.cfg.AgentBinDir)
	if binDir == "" {
		binDir = "bin/agents"
	}

	candidate := filepath.Join(binDir, primary)
	serveName := primary
	info, err := os.Stat(candidate)
	if (err != nil || info.IsDir()) && fallback != "" {
		fbPath := filepath.Join(binDir, fallback)
		if fbInfo, fbErr := os.Stat(fbPath); fbErr == nil && !fbInfo.IsDir() {
			candidate = fbPath
			serveName = fallback
			err = nil
		}
	}
	if err != nil {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("Agent binary %q is not built on this server.", primary))
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, serveName))
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, candidate)
}

func (s *Server) handleEnrollExchange(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token    string `json:"token"`
		OS       string `json:"os"`
		Arch     string `json:"arch"`
		Hostname string `json:"hostname"`
		DeviceID string `json:"deviceId"`
		Label    string `json:"label"`
		Kind     string `json:"kind"`
	}
	if err := readJSONBody(w, r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	if strings.TrimSpace(body.Token) == "" {
		writeErr(w, http.StatusBadRequest, "Enrollment token is required.")
		return
	}

	store := s.ensureDeviceStore()
	res, err := store.ExchangeEnrollmentToken(r.Context(), body.Token)
	if err != nil {
		writeEnrollmentTokenError(w, err)
		return
	}
	s.consumeEnrollmentTokenCache(body.Token)

	if strings.TrimSpace(body.OS) != "" || strings.TrimSpace(body.Arch) != "" {
		_ = store.TouchLastSeen(r.Context(), res.Device.ID, strings.TrimSpace(body.OS), strings.TrimSpace(body.Arch), nil)
	}

	origin := s.requestBaseURL(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"hubWsUrl": hubWSURLFromBase(origin),
		"deviceId": res.Device.ID,
		"token":    res.Token,
		"label":    res.Device.Name,
		"kind":     res.Device.Kind,
	})
}
