.DEFAULT_GOAL := help
SHELL := /bin/sh

GO ?= go
BIN_DIR ?= bin
BINARY ?= $(BIN_DIR)/detent
GO_FILES = $(shell find . -name '*.go' -type f -not -path './bin/*' -not -path './var/*' -not -path './examples/*')
GO_LINT = test -z "$$(gofmt -l $(GO_FILES))" && $(GO) vet ./...

.PHONY: help build run format lint test race coverage verify clean install-hooks install-skills install-config verify-skills test-scripts setup preflight smoke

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

verify: ## Run formatting, vet, tests, race, coverage, scripts, skills, and build verification
	$(MAKE) verify-skills
	$(MAKE) test-scripts
	$(MAKE) lint
	$(MAKE) test
	$(MAKE) race
	$(MAKE) coverage
	$(GO) build -o /dev/null ./...

clean: ## Remove build artifacts (runtime data under var/ is preserved)
	rm -rf $(BIN_DIR) build coverage.out

install-hooks: ## Configure repository-local Git hooks
	git config --local core.hooksPath .githooks
	chmod +x .githooks/pre-commit .githooks/pre-push

install-skills: ## Install missing Claude skill symlinks idempotently
	sh scripts/install-skills.sh

install-config: ## Create a local .env from .env.example when missing (idempotent, permissions 600)
	sh scripts/install-config.sh

verify-skills: ## Validate canonical skills, Claude symlinks, and CLAUDE.md
	sh scripts/install-skills.sh --check

test-scripts: ## Run tests for repository setup scripts
	sh scripts/install-skills.test.sh
	sh scripts/install-config.test.sh
	sh scripts/pre-commit.test.sh

setup: ## Configure repository-local hooks, Claude skills, and local .env
	$(MAKE) install-hooks
	$(MAKE) install-skills
	$(MAKE) install-config
	$(MAKE) verify-skills

preflight: ## Build and run fail-closed provider/sandbox preflight (requires provider CLIs)
	$(MAKE) build
	$(BINARY) preflight

smoke: ## Run opt-in read-only real-provider smoke tests (consumes provider quota)
	RUN_PROVIDER_SMOKE=1 $(GO) test ./internal/provider -run TestProviderSmokeReadOnly -v
