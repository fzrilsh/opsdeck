-include Makefile.local

.PHONY: test build-web build-server build-agent build-agents-all build-hp-agent install-agent install-hp-agent build deploy

SSH_KEY ?= ~/.ssh/id_ed25519
SSH_PORT ?= 22
SSH_TARGET ?= deploy@your-server-ip
REMOTE_DIR ?= /opt/opsdeck
SSH_CMD = ssh -o BatchMode=yes -o ConnectTimeout=8 -i $(SSH_KEY) -p $(SSH_PORT)
AGENT_ID ?= dev.opsdeck.agent
AGENT_LOCAL_BIN ?= $(HOME)/.local/bin/opsdeck-agent
AGENT_SIGN_IDENTITY ?=

test:
	go vet ./...
	go test -v ./...

build-web:
	cd web && npm run typecheck && npm run build

build-server:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o bin/opsdeck-server ./cmd/opsdeck-server

build-agent:
	GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o bin/opsdeck-agent ./cmd/opsdeck-agent
	@if [ -n "$(AGENT_SIGN_IDENTITY)" ] && security find-identity -v -p codesigning 2>/dev/null | grep -Fq "$(AGENT_SIGN_IDENTITY)"; then \
		codesign --force --sign "$(AGENT_SIGN_IDENTITY)" --identifier "$(AGENT_ID)" bin/opsdeck-agent; \
	else \
		codesign --force --sign - --identifier "$(AGENT_ID)" bin/opsdeck-agent; \
	fi

install-agent: build-agent
	cp -f bin/opsdeck-agent $(AGENT_LOCAL_BIN)
	chmod +x $(AGENT_LOCAL_BIN)
	xattr -c $(AGENT_LOCAL_BIN) 2>/dev/null || true
	@if [ -n "$(AGENT_SIGN_IDENTITY)" ] && security find-identity -v -p codesigning 2>/dev/null | grep -Fq "$(AGENT_SIGN_IDENTITY)"; then \
		codesign --force --sign "$(AGENT_SIGN_IDENTITY)" --identifier "$(AGENT_ID)" $(AGENT_LOCAL_BIN); \
	else \
		codesign --force --sign - --identifier "$(AGENT_ID)" $(AGENT_LOCAL_BIN); \
	fi
	launchctl kickstart -k "gui/$$(id -u)/$(AGENT_ID)"

build: build-web build-server build-agent build-agents-all build-hp-agent

build-agents-all: build-agent
	mkdir -p bin/agents
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o bin/agents/opsdeck-agent-windows-amd64.exe ./cmd/opsdeck-agent
	CGO_ENABLED=0 GOOS=windows GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o bin/agents/opsdeck-agent-windows-arm64.exe ./cmd/opsdeck-agent
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o bin/agents/opsdeck-agent-linux-amd64 ./cmd/opsdeck-agent
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o bin/agents/opsdeck-agent-linux-arm64 ./cmd/opsdeck-agent
	cp -f bin/opsdeck-agent bin/agents/opsdeck-agent-darwin-arm64

build-hp-agent:
	CGO_ENABLED=0 GOOS=android GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o bin/opsdeck-hp-agent ./cmd/opsdeck-hp-agent

install-hp-agent: build-hp-agent
	scp -o BatchMode=yes -o ConnectTimeout=8 bin/opsdeck-hp-agent hp-server:/data/data/com.termux/files/home/srv/apps/opsdeck-hp-agent/opsdeck-hp-agent
	ssh -o BatchMode=yes -o ConnectTimeout=8 hp-server 'chmod 755 ~/srv/apps/opsdeck-hp-agent/opsdeck-hp-agent && sv restart "$$PREFIX/var/service/opsdeck-hp-agent"'

deploy: build
	rsync -az --delete -e "$(SSH_CMD)" Dockerfile bin/opsdeck-server $(SSH_TARGET):$(REMOTE_DIR)/
	rsync -az --delete -e "$(SSH_CMD)" bin/agents/ $(SSH_TARGET):$(REMOTE_DIR)/agents/
	rsync -az --delete -e "$(SSH_CMD)" web/dist/ $(SSH_TARGET):$(REMOTE_DIR)/web/dist/
	$(SSH_CMD) $(SSH_TARGET) "cd $(REMOTE_DIR) && docker compose up -d --build opsdeck && docker compose ps"
