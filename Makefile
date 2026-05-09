.PHONY: install build build-frontend run genqlient lint lint-frontend test test-frontend test-cov check ci clean help

# Default target
.DEFAULT_GOAL := help

# Variables
BINARY_NAME := symphony
BIN_DIR := bin
COVERAGE_FILE := coverage.out
FRONTEND_DIR := frontend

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

## check: Run lint + test
check: lint test

## ci: Run lint + test with coverage
ci: lint test-cov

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
