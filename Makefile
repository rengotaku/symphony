.PHONY: install build build-frontend run genqlient lint lint-frontend format-check test test-frontend test-coverage-frontend test-cov test-cov-check test-race vet build-check goimports-check migration-smoke genqlient-drift e2e-smoke check ci clean help install-sandbox sandbox-check bench-persistence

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
AWK := $(shell command -v awk 2>/dev/null || command -v mawk 2>/dev/null || echo /usr/bin/mawk)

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

## format-check: Check frontend formatting with prettier
format-check:
	cd $(FRONTEND_DIR) && npm run format:check

GO_PKGS := $(shell go list ./... | grep -v '$(FRONTEND_DIR)/')

## test: Run Go tests
test:
	go test $(GO_PKGS)

## test-frontend: Run frontend tests
test-frontend:
	cd $(FRONTEND_DIR) && npm run test

## test-coverage-frontend: Run frontend tests with coverage threshold check
test-coverage-frontend:
	cd $(FRONTEND_DIR) && npm run test:coverage

## vet: Run go vet
vet:
	go vet ./...

## build-check: Verify all packages compile (catches build-tag differences)
build-check:
	go build ./...

## goimports-check: Verify import formatting with goimports (exit 1 if any file would change)
goimports-check:
	@if ! command -v goimports >/dev/null 2>&1; then \
		echo "goimports not found; install with: go install golang.org/x/tools/cmd/goimports@latest"; \
		exit 1; \
	fi
	@out=$$(goimports -l -local symphony .); \
	if [ -n "$$out" ]; then \
		echo "goimports: the following files need formatting:"; \
		echo "$$out"; \
		exit 1; \
	fi

## test-race: Run Go tests with the race detector
test-race:
	go test -race $(GO_PKGS)

## migration-smoke: Run up-down-up migration smoke test
migration-smoke:
	go test -v -run TestMigrationSmoke ./internal/metrics/...

## genqlient-drift: Fail if generated GraphQL client is out of sync with schema
genqlient-drift: genqlient
	git diff --exit-code -- internal/projects/generated.go

## e2e-smoke: Build binary, start web server, smoke-test key API endpoints
e2e-smoke:
	./scripts/e2e-smoke.sh

## test-cov: Run tests with coverage
test-cov:
	go test -coverprofile=$(COVERAGE_FILE) $(GO_PKGS)
	go tool cover -func=$(COVERAGE_FILE)

## test-cov-check: Run test-cov and fail if total coverage < MIN_COVERAGE (default $(MIN_COVERAGE)%)
test-cov-check: test-cov
	@total=$$(go tool cover -func=$(COVERAGE_FILE) | $(AWK) '/^total:/ {print $$3}' | tr -d '%'); \
	echo "Total coverage: $$total% (minimum: $(MIN_COVERAGE)%)"; \
	$(AWK) -v t="$$total" -v m="$(MIN_COVERAGE)" 'BEGIN { if (t+0 < m+0) exit 1 }' || { \
		echo "FAIL: coverage $$total% is below minimum $(MIN_COVERAGE)%"; exit 1; }

## check: Run lint + test
check: lint test

## ci: Run lint + static checks + tests + frontend checks
ci: lint vet build-check test-cov-check lint-frontend format-check test-frontend

## install-sandbox: Copy sandbox/{CLAUDE.md,settings.json,hooks,rules,skills.allowlist,bin,skills} to ~/.config/symphony/sandbox/
install-sandbox:
	@mkdir -p $(SANDBOX_DST)/rules $(SANDBOX_DST)/hooks $(SANDBOX_DST)/bin
	cp $(SANDBOX_SRC)/CLAUDE.md $(SANDBOX_DST)/CLAUDE.md
	cp $(SANDBOX_SRC)/settings.json $(SANDBOX_DST)/settings.json
	cp $(SANDBOX_SRC)/skills.allowlist $(SANDBOX_DST)/skills.allowlist
	rsync -a --delete $(SANDBOX_SRC)/rules/ $(SANDBOX_DST)/rules/
	rsync -a --delete $(SANDBOX_SRC)/hooks/ $(SANDBOX_DST)/hooks/
	# #416: PATH-front shim that records every `gh` invocation as a
	# kind:"gh_invoke" line in $SYMPHONY_ACTION_LOG. Mode bits must stay
	# executable across rsync.
	rsync -a --delete --chmod=u+rwx,go+rx $(SANDBOX_SRC)/bin/ $(SANDBOX_DST)/bin/
	# In-repo skill overrides: sync sandbox/skills/ so skillcache.Sync() can
	# prefer these over ~/.claude/skills/ (fixes host-specific path references).
	@if [ -d $(SANDBOX_SRC)/skills ]; then \
		mkdir -p $(SANDBOX_DST)/skills; \
		rsync -a --delete $(SANDBOX_SRC)/skills/ $(SANDBOX_DST)/skills/; \
	fi
	@echo "sandbox installed at $(SANDBOX_DST)"
	@echo "skills cache will be (re)built on the next 'symphony daemon' start"

## sandbox-check: Verify sandbox/{CLAUDE.md,settings.json,rules,skills.allowlist,bin/gh} are present at ~/.config/symphony/sandbox/
sandbox-check:
	@missing=0; \
	for f in CLAUDE.md settings.json skills.allowlist bin/gh; do \
	  test -f $(SANDBOX_DST)/$$f || { echo "missing: $(SANDBOX_DST)/$$f"; missing=1; }; \
	done; \
	test -d $(SANDBOX_DST)/rules || { echo "missing: $(SANDBOX_DST)/rules/"; missing=1; }; \
	test -x $(SANDBOX_DST)/bin/gh || { echo "not executable: $(SANDBOX_DST)/bin/gh"; missing=1; }; \
	for stale in CLAUDE-qa.md CLAUDE-issue-ops.md CLAUDE-pr-ops.md rules/qa-role.md rules/issue-ops-role.md rules/pr-ops-role.md rules/role.md; do \
	  test -e $(SANDBOX_DST)/$$stale && echo "warning: $(SANDBOX_DST)/$$stale exists but is no longer used (#77 unified sandbox); rerun 'make install-sandbox' to clean up" || true; \
	done; \
	if [ $$missing -ne 0 ]; then echo "run 'make install-sandbox' to fix"; exit 1; fi; \
	echo "sandbox OK"

## bench-persistence: Run parallel-write stress benchmarks on metrics store (#371)
##   N=4/8/16/32 goroutines mix SetLastSeenStatus / InsertSysEvent / InsertBotEvent.
##   Reports busy / p50_ms / p95_ms / p99_ms / writes-per-sec. CI excluded — heavy.
##   Override window with BENCHTIME (default 5s), e.g. `BENCHTIME=10s make bench-persistence`.
BENCHTIME ?= 5s
bench-persistence:
	go test -run=^$$ -bench=BenchmarkParallelWrites -benchtime=$(BENCHTIME) -benchmem ./internal/metrics/...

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
