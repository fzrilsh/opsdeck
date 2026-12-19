# Contributing to OpsDeck

Thank you for your interest in contributing to OpsDeck.

## Prerequisites

- Go 1.26+
- Node.js 20+ and npm
- PostgreSQL 16 with `pgvector` (required only for live database testing; unit tests automatically fall back to in-memory/SQLite stores)
- Optional: Docker, `restic`, `rclone`

## Local Setup

1. Copy `.env.example` to `.env` and fill in local values.
2. Start the backend and web dev server:

```bash
go run ./cmd/opsdeck-server
```

```bash
cd web
npm install
npm run dev
```

3. For machine-specific deploy paths or macOS code signing identities, create a gitignored `Makefile.local` instead of editing `Makefile`.

## Running Checks

Before opening a pull request, verify:

```bash
go vet ./...
go test -count=1 ./...
cd web && npm run typecheck && npm run build
```

## Cross-Platform Agent Builds

Build all server and agent targets:

```bash
make build
```

This compiles:

- `bin/opsdeck-server` (`linux/amd64`)
- `bin/opsdeck-agent` (`darwin/arm64`)
- `bin/opsdeck-hp-agent` (`android/arm64`)
- `bin/agents/opsdeck-agent-windows-amd64.exe`
- `bin/agents/opsdeck-agent-linux-amd64`
- `bin/agents/opsdeck-agent-linux-arm64`
- `bin/agents/opsdeck-agent-darwin-arm64`

## Pull Request Checklist

- Keep changes focused and covered by unit tests where applicable.
- Do not commit secrets, `.env` files, personal IPs, domains, or machine-specific paths.
- Keep UI changes responsive across desktop and mobile viewports.
