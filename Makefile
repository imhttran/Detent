.DEFAULT_GOAL := help
SHELL := /bin/sh

GO ?= go
BIN_DIR ?= bin
BINARY ?= $(BIN_DIR)/detent
HOST_OS ?= $(shell uname -s 2>/dev/null || echo unknown)
MACOS_SANDBOX ?= /usr/bin/sandbox-exec
GO_FILES = $(shell find . -name '*.go' -type f -not -path './bin/*' -not -path './var/*' -not -path './examples/*')
GO_LINT = test -z "$$(gofmt -l $(GO_FILES))" && $(GO) vet ./...

.PHONY: dist verify-stacks help build run format lint test race coverage race-coverage verify verify-permissions verify-linux verify-macos verify-build clean install-hooks install-skills verify-skills test-scripts setup preflight smoke

help: ## Display available targets
	@grep -hE '^[a-zA-Z0-9_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}'

build: ## Build bin/detent
	mkdir -p $(BIN_DIR)
	$(GO) build -o $(BINARY) ./cmd/detent

run: ## Run Detent from source (ARGS="help" or target arguments)
	$(GO) run ./cmd/detent $(ARGS)

format: ## Apply Go formatting
	$(GO) fmt ./...

lint: ## Check Go formatting and run go vet
	$(GO_LINT)

test: ## Run automated tests
	$(GO) test ./...

race: ## Run automated tests with the race detector
	$(GO) test -race ./...

coverage: ## Generate Go statement coverage
	mkdir -p build
	$(GO) test -coverprofile=build/coverage.out ./...
	$(GO) tool cover -func=build/coverage.out

race-coverage: ## Run automated tests with the race detector and statement coverage
	mkdir -p build
	$(GO) test -race -coverprofile=build/coverage.out ./...
	$(GO) tool cover -func=build/coverage.out

verify-build: ## Verify all packages build
	$(GO) build -o /dev/null ./...

# One combined race+coverage Go test pass runs the full suite for both gates.
verify-linux: ## Run the complete platform-independent verification gate (Ubuntu CI, plus Linux sandbox integration on Linux)
	$(MAKE) verify-skills
	$(MAKE) test-scripts
	$(MAKE) lint
	$(MAKE) race-coverage
	$(MAKE) verify-build
	@if [ "$(HOST_OS)" = "Linux" ]; then RUN_SANDBOX_VERIFY=1 $(GO) test -count=1 -v ./internal/workspace -run '^Test(Linux)?Sandbox'; fi

verify-macos: ## Run macOS-specific verification (requires macOS with Seatbelt sandbox-exec)
	@if [ "$(HOST_OS)" != "Darwin" ]; then \
		printf 'verify-macos: unsupported platform %s; requires macOS (Darwin).\n' "$(HOST_OS)" >&2; \
		exit 1; \
	fi
	@if [ ! -x "$(MACOS_SANDBOX)" ]; then \
		printf 'verify-macos: required macOS sandbox %s is missing or not executable.\n' "$(MACOS_SANDBOX)" >&2; \
		exit 1; \
	fi
	$(MAKE) verify-skills
	$(MAKE) test-scripts
	$(MAKE) verify-build
	RUN_SANDBOX_VERIFY=1 $(GO) test -count=1 -v ./internal/workspace
	$(GO) test -count=1 -v ./cmd/detent -run '^TestStandaloneCLIWorkflowExample$$'
	$(GO) test -count=1 -v ./internal/workflow -run '^(TestTerminalPrompter.*|TestApprovalPendingNonTTYAndResume|TestAwaitingHumanErrorMessage|TestPrintableEscapesTerminalControls)$$'
	$(GO) test -count=1 -v ./internal/provider -run '^TestClaudeTimeoutAndCancel$$'

verify: ## Run the complete local verification gate
	$(MAKE) verify-linux

dist: ## Build reproducible release archives and SHA256SUMS in dist/ (VERSION=vX.Y.Z)
	$(GO) run ./scripts/release -version "$(VERSION)" -out dist

clean: ## Remove build artifacts (runtime data under var/ is preserved)
	rm -rf $(BIN_DIR) build dist coverage.out

install-hooks: ## Configure repository-local Git hooks
	git config --local core.hooksPath .githooks
	chmod +x .githooks/pre-commit .githooks/pre-push

install-skills: ## Install missing Claude skill symlinks idempotently
	sh scripts/install-skills.sh

install-config: ## Create a local .env from .env.example when missing (idempotent, permissions 600)
	sh scripts/install-config.sh

verify-skills: ## Validate lifecycle and operator skills, Claude symlinks, and CLAUDE.md
	sh scripts/install-skills.sh --check

test-scripts: ## Run tests for repository setup scripts
	sh scripts/install-skills.test.sh
	sh scripts/pre-push.test.sh
	sh scripts/ci-workflows.test.sh
	sh scripts/install.test.sh

setup: ## Configure repository-local hooks, Claude skills, and local .env
	$(MAKE) install-hooks
	$(MAKE) install-skills
	$(MAKE) install-config
	$(MAKE) verify-skills

preflight: ## Build and run fail-closed provider/sandbox preflight (requires provider CLIs)
	$(MAKE) build
	$(BINARY) preflight

verify-stacks: ## Run opt-in sandbox verification of the Go/Java/Rust/Python target examples (needs local toolchains)
	RUN_STACK_VERIFY=1 $(GO) test -count=1 -v ./internal/config -run '^TestStackExamplesInSandbox$$'

verify-permissions: ## Run opt-in write-scope enforcement checks against the installed Claude Code and Ollama CLIs (scripted local endpoint, no quota)
	RUN_PROVIDER_PERMISSIONS=1 $(GO) test -count=1 -v ./internal/provider -run '^TestInstalledCLIEnforcesWriteScope$$'

smoke: ## Run opt-in read-only real-provider smoke tests (consumes provider quota)
	RUN_PROVIDER_SMOKE=1 $(GO) test ./internal/provider -run TestProviderSmokeReadOnly -v
