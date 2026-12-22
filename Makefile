.PHONY: all build run test e2e e2e-agents clean pm2-start pm2-stop pm2-restart pm2-logs e2e-live

BINARY_NAME=agy-gram
BIN_DIR=bin
MAIN_SRC=cmd/agy-gram/main.go

all: build

build:
	@mkdir -p $(BIN_DIR)
	@echo "Building $(BINARY_NAME)..."
	go build -ldflags="-s -w" -o $(BIN_DIR)/$(BINARY_NAME) $(MAIN_SRC)
	@echo "Build successful: $(BIN_DIR)/$(BINARY_NAME)"

run: build
	./$(BIN_DIR)/$(BINARY_NAME)

test:
	go test -v ./...

# Versions the end-to-end tests were last run with.
E2E_AGENTS_DIR ?= .e2e-agents
E2E_PACKAGES = opencode-ai@1.19.6 @agentclientprotocol/claude-agent-acp@0.119.0 @agentclientprotocol/codex-acp@2.16.1

# Install the agent CLIs used by the end-to-end tests into $(E2E_AGENTS_DIR).
e2e-agents:
	@mkdir -p $(E2E_AGENTS_DIR)
	cd $(E2E_AGENTS_DIR) && ( [ -f package.json ] || echo '{"name":"agent-gram-e2e","private":true}' > package.json ) && npm install --no-audit --no-fund $(E2E_PACKAGES)

# Real agents, mock model, fake Telegram: see internal/e2e.
e2e:
	AGENT_GRAM_E2E_BIN=$(abspath $(E2E_AGENTS_DIR))/node_modules/.bin go test -tags e2e -count=1 -v ./internal/e2e/

# OpenCode on a real hosted model (a free OpenCode Zen model by default), whole bot, fake Telegram.
LIVE_MODEL ?= opencode/deepseek-v4.1-flash-free
e2e-live:
	AGENT_GRAM_E2E_LIVE_MODEL=$(LIVE_MODEL) AGENT_GRAM_E2E_BIN=$(abspath $(E2E_AGENTS_DIR))/node_modules/.bin go test -tags e2e -count=1 -v -timeout 30m -run TestOpenCodeLiveModel ./internal/e2e/

clean:
	@rm -rf $(BIN_DIR)
	@echo "Cleaned build artifacts."

pm2-start: build
	pm2 start ecosystem.config.js

pm2-stop:
	pm2 stop agy-gram

pm2-restart: build
	@touch /tmp/agy_gram_restarting
	@echo "Scheduling graceful detached restart of agy-gram in 2s..."
	@nohup sh -c 'sleep 2 && pm2 restart agy-gram' >/dev/null 2>&1 &
	@echo "Restart scheduled."

pm2-logs:
	pm2 logs agy-gram
