# OpsDeck

OpsDeck is a self-hosted infrastructure control plane, encrypted offsite backup manager, and multi-device personal AI agent. It runs a single Go hub backed by PostgreSQL (`pgvector`) and connects macOS, Windows, Linux, and Android devices over outbound WebSockets without requiring inbound ports on managed machines.

## Features

- **Dynamic Multi-Device Hub**: The host running `opsdeck-server` automatically registers as the local hub. Add servers, workstations, or standby nodes dynamically from the UI with capability-driven tabs (`Workloads`, `Ports`, `Terminal`, `Remote Desktop`, `Standby`).
- **Cross-Platform Outbound Agents**: One modular Go codebase (`cmd/opsdeck-agent`) compiles for `darwin/arm64`, `linux/amd64`, `linux/arm64`, `windows/amd64`, and `windows/arm64`, plus a lightweight Android Termux standby agent (`cmd/opsdeck-hp-agent`).
- **Unified PostgreSQL + `pgvector` Storage**: Stores devices, enrollment tokens, chat sessions, messages, semantic memories, desktop flow history, push subscriptions, PIN auth state, backup configs, and audit logs in a single database. Automatically migrates legacy SQLite/JSON files once on first boot.
- **Interactive PTY / ConPTY Terminal**: Browser terminal over the existing outbound WebSocket tunnel using native Unix PTY (`/dev/ptmx`) on macOS/Linux and Windows ConPTY (`CreatePseudoConsole`) for PowerShell on Windows. No SSH server required on managed devices.
- **Browser Remote Desktop (noVNC) + Agent Sidebar**: Tunnels local VNC (`127.0.0.1:5900`) over WebSocket into an embedded noVNC viewer with a collapsible AI agent overlay sidebar.
- **Multi-Device Personal AI Agent**: Supports Google AI Studio and Groq API key pools with failover, voice calls (STT/TTS), file uploads, native macOS Accessibility tree desktop control, cold-start hydration detection, self-healing Flow History, and capability-based tool routing across connected devices.
- **Encrypted Offsite Backup (`restic` + `rclone`)**: Leader-follower backups to Google Drive (or any `rclone` remote) with database dump pre-verification, progress streaming, periodic integrity checks, SLA monitoring, and PIN-gated Recovery Kit downloads with audit logging.
- **Per-Device Alerts & Web Push**: Smart defaults notify when `server` or `standby` nodes go offline while keeping offline alerts off for `workstation` laptops by default. Disk alerts use configurable per-device GB thresholds (default `5 GB`, set `0` to disable).

## Architecture

```text
+-----------------------------------------------------------------------+
|  Browser / PWA (React + Vite + Tailwind + xterm.js + noVNC)           |
+-----------------------------------+-----------------------------------+
                                    | HTTPS / WSS (PIN Session Auth)
+-----------------------------------v-----------------------------------+
|  OpsDeck Hub (opsdeck-server, Go)                                     |
|  - Multi-Device WS Hub (RPC, Telemetry, PTY, VNC, TTS streams)        |
|  - Device Registry & Enrollment Installer (/install/win, /unix)       |
|  - Backup Scheduler (restic + rclone) & Alert Monitor (Web Push)      |
|  - Personal AI Agent Orchestrator (Multi-Device Tools & Flow Engine)  |
+-------------------+-----------------------------------+---------------+
                    |                                   |
        +-----------v-----------+                       | Outbound WSS
        | PostgreSQL 16         |                       | (Per-Device Bearer Token)
        | + pgvector + tsvector |       +---------------+---------------+
        +-----------------------+       |               |               |
                                 +------v------+ +------v------+ +------v------+
                                 | macOS Agent | | Windows     | | Linux /     |
                                 | AX + VNC +  | | ConPTY +    | | Android     |
                                 | PTY + TTS   | | Drives + VNC| | PTY + Docker|
                                 +-------------+ +-------------+ +-------------+
```

## Quickstart (Docker Compose)

1. Clone the repository and prepare environment variables:

```bash
git clone https://github.com/fzrilsh/opsdeck.git
cd opsdeck
cp .env.example .env
```

2. Edit `.env` and set strong values for:
   - `OPSDECK_PIN`
   - `OPSDECK_SESSION_SECRET`
   - `POSTGRES_PASSWORD`
   - `OPSDECK_PUBLIC_URL` (for example `https://opsdeck.example.com`)

3. Build the server, web UI, and cross-platform agent binaries (optional if you only need the hub container, or run `make build-agents-all` so `/install/*` can serve binaries):

```bash
make build-agents-all
mkdir -p agents && cp -f bin/agents/* agents/
```

4. Start PostgreSQL (`pgvector`) and OpsDeck:

```bash
docker compose up -d --build
```

5. Open `http://127.0.0.1:8000` (or your reverse-proxied HTTPS URL) and sign in with `OPSDECK_PIN`.

## Enrolling Devices

1. Go to **Devices** and click **+ Add Device**.
2. Choose a name, kind (`Workstation`, `Server`, or `Standby`), OS (`Windows`, `Linux`, `macOS`, or `Android`), and alert preferences.
3. OpsDeck generates a single-use enrollment token (valid for 15 minutes) and a one-line install command:
   - **Windows (PowerShell)**: downloads `opsdeck-agent-windows-amd64.exe`, exchanges the enrollment token, and registers a Task Scheduler job at logon so it runs in the interactive desktop session. Toggle **Include TightVNC** to optionally install TightVNC via `winget` bound to `127.0.0.1:5900` for Remote Desktop.
   - **Linux / macOS**: downloads the matching architecture binary to `~/.local/bin/opsdeck-agent`, exchanges the enrollment token, and sets up a systemd user unit (Linux) or LaunchAgent (macOS).
4. Manage device names, alert thresholds, token rotation, token revocation, and deletion from the per-device **Settings** dialog.

## Optional Integration: PR Automation

OpsDeck includes an optional monitoring and control integration for the companion open-source **PR Automation** project:

- Companion repository: https://github.com/fzrilsh/pr-automation

By default, PR Automation is **disabled and hidden** from the OpsDeck navigation sidebar and Overview screen. To connect an instance:

1. Open the **Integrations** button in OpsDeck (sidebar footer on desktop, header on mobile).
2. Enable **PR Automation**, enter your instance `Base URL` and optional `Public URL`, and save.
3. You can also preconfigure it via `PR_AUTOMATION_BASE_URL` and `PR_AUTOMATION_PUBLIC_URL` in `.env`.

If you do not run PR Automation, leave it disabled and OpsDeck will make zero requests to it.

## Security Model

- **PIN Authentication**: Protected API routes and WebSocket endpoints require an authenticated session cookie. PIN changes revoke prior sessions.
- **Per-Device Tokens**: Each enrolled device receives a unique random token stored only as a SHA-256 hash. Tokens can be rotated or revoked individually, immediately disconnecting the target agent.
- **Single-Use Enrollment**: Enrollment tokens expire after 15 minutes, are invalidated upon exchange, and installer endpoints strictly validate host headers to prevent script injection.
- **Recovery Kit Re-Auth**: Downloading the backup Recovery Kit requires re-entering `OPSDECK_PIN`, serves with `Cache-Control: no-store`, and writes an audit entry.
- **Agent Safety Gates**: Destructive or external actions require explicit user confirmation before execution. Builtin tools never expose raw encryption keys or `rclone.conf` contents to the LLM context.

## Local Development

```bash
# Run Go checks and tests
go vet ./...
go test -count=1 ./...

# Typecheck and build web UI
cd web && npm run typecheck && npm run build

# Build server + all agent binaries
make build
```

For machine-specific deploy variables or macOS signing identities, create a local `Makefile.local` file (automatically gitignored):

```makefile
SSH_KEY = ~/.ssh/my-server-key
SSH_PORT = 22
SSH_TARGET = deploy@your-server
REMOTE_DIR = /opt/opsdeck
```

## License

MIT License. See [LICENSE](LICENSE).
