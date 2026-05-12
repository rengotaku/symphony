.PHONY: install build build-frontend run genqlient lint lint-frontend test test-frontend test-cov test-cov-check check ci clean help install-sandbox sandbox-check

SANDBOX_SRC := sandbox
SANDBOX_DST := $(HOME)/.config/symphony/sandbox

# Default target
.DEFAULT_GOAL := help

# Variables
BINARY_NAME := symphony
BIN_DIR := bin
COVERAGE_FILE := coverage.out
FRONTEND_DIR := frontend
MIN_COVERAGE ?= 39

## install: Install Go modules and frontend deps
install:
	go mod download
	cd $(FRONTEND_DIR) && npm ci

## build-frontend: Build the React SPA into internal/static/dist
build-frontend:
	cd $(FRONTEND_DIR) && npm run build
	@touch internal/static/dist/.gitkeep

## build: Build the binary
build:
	go build -o $(BIN_DIR)/$(BINARY_NAME) .

## run: Run the CLI (use ARGS="..." to pass arguments)
run:
	go run main.go $(ARGS)

## genqlient: Generate GraphQL client from schema
genqlient:
	go run github.com/Khan/genqlient

## lint: Run golangci-lint
lint:
	golangci-lint run

## lint-frontend: Run frontend linter
lint-frontend:
	cd $(FRONTEND_DIR) && npm run lint

GO_PKGS := $(shell go list ./... | grep -v '$(FRONTEND_DIR)/')

## test: Run Go tests
test:
	go test $(GO_PKGS)

## test-frontend: Run frontend tests
test-frontend:
	cd $(FRONTEND_DIR) && npm run test

## test-cov: Run tests with coverage
test-cov:
	go test -coverprofile=$(COVERAGE_FILE) $(GO_PKGS)
	go tool cover -func=$(COVERAGE_FILE)

## test-cov-check: Run test-cov and fail if total coverage < MIN_COVERAGE (default $(MIN_COVERAGE)%)
test-cov-check: test-cov
	@total=$$(go tool cover -func=$(COVERAGE_FILE) | awk '/^total:/ {print $$3}' | tr -d '%'); \
	echo "Total coverage: $$total% (minimum: $(MIN_COVERAGE)%)"; \
	awk -v t="$$total" -v m="$(MIN_COVERAGE)" 'BEGIN { if (t+0 < m+0) exit 1 }' || { \
		echo "FAIL: coverage $$total% is below minimum $(MIN_COVERAGE)%"; exit 1; }

## check: Run lint + test
check: lint test

## ci: Run lint + test with coverage threshold check
ci: lint test-cov-check

## install-sandbox: Copy sandbox/{CLAUDE.md,CLAUDE-*.md,settings.json,hooks,rules,skills.allowlist} to ~/.config/symphony/sandbox/
install-sandbox:
	@mkdir -p $(SANDBOX_DST)/rules $(SANDBOX_DST)/hooks
	cp $(SANDBOX_SRC)/CLAUDE.md $(SANDBOX_DST)/CLAUDE.md
	cp $(SANDBOX_SRC)/CLAUDE-issue-ops.md $(SANDBOX_DST)/CLAUDE-issue-ops.md
	cp $(SANDBOX_SRC)/CLAUDE-pr-ops.md $(SANDBOX_DST)/CLAUDE-pr-ops.md
	cp $(SANDBOX_SRC)/CLAUDE-qa.md $(SANDBOX_DST)/CLAUDE-qa.md
	cp $(SANDBOX_SRC)/settings.json $(SANDBOX_DST)/settings.json
	cp $(SANDBOX_SRC)/skills.allowlist $(SANDBOX_DST)/skills.allowlist
	rsync -a --delete $(SANDBOX_SRC)/rules/ $(SANDBOX_DST)/rules/
	rsync -a --delete $(SANDBOX_SRC)/hooks/ $(SANDBOX_DST)/hooks/
	@echo "sandbox installed at $(SANDBOX_DST)"
	@echo "skills cache will be (re)built on the next 'symphony daemon' start"

## sandbox-check: Verify sandbox/{CLAUDE.md,CLAUDE-*.md,settings.json,rules,skills.allowlist} are present at ~/.config/symphony/sandbox/
sandbox-check:
	@missing=0; \
	for f in CLAUDE.md CLAUDE-issue-ops.md CLAUDE-pr-ops.md CLAUDE-qa.md settings.json skills.allowlist; do \
	  test -f $(SANDBOX_DST)/$$f || { echo "missing: $(SANDBOX_DST)/$$f"; missing=1; }; \
	done; \
	test -d $(SANDBOX_DST)/rules || { echo "missing: $(SANDBOX_DST)/rules/"; missing=1; }; \
	test -f $(SANDBOX_DST)/rules/role.md && echo "warning: $(SANDBOX_DST)/rules/role.md exists but is no longer used; per-mode role guidance is delivered via CLAUDE-<mode>.md instead" || true; \
	if [ $$missing -ne 0 ]; then echo "run 'make install-sandbox' to fix"; exit 1; fi; \
	echo "sandbox OK"

## clean: Remove build artifacts
clean:
	rm -rf $(BIN_DIR)/ $(COVERAGE_FILE)
	@if [ -d $(FRONTEND_DIR) ]; then rm -rf $(FRONTEND_DIR)/node_modules $(FRONTEND_DIR)/coverage; fi
	find internal/static/dist -mindepth 1 ! -name '.gitkeep' -delete 2>/dev/null || true

## help: Show this help
help:
	@echo "Usage: make [target]"
	@echo ""
	@echo "Targets:"
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/## /  /'
