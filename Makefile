# Makefile for slacktty
# ============================================================================

# ============================================================================
# Configuration
# ============================================================================

BINARY   ?= slacktty
CMD_PATH := .

GOOS        ?= $(shell go env GOOS)
GOARCH      ?= $(shell go env GOARCH)
CGO_ENABLED := 0

VERSION     ?= $(shell cat VERSION 2>/dev/null || echo dev)
COMMIT_HASH := $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")

LDFLAGS := -s -w

GOLANGCI_VERSION ?= 2.13.2

GOBIN ?= $(shell go env GOPATH)/bin
GOCMD ?= go

COVERAGE_DIR       ?= .coverage
COVERAGE_PROFILE   ?= $(COVERAGE_DIR)/coverage.out
COVERAGE_THRESHOLD ?= 50

CYAN  := \033[36m
GREEN := \033[32m
RED   := \033[31m
RESET := \033[0m

# ============================================================================
# Default target
# ============================================================================

.PHONY: all
all: fmt vet build

# ============================================================================
##@ General
# ============================================================================

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\n$(CYAN)Usage:$(RESET)\n  make $(GREEN)<target>$(RESET)\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  $(GREEN)%-20s$(RESET) %s\n", $$1, $$2 } /^##@/ { printf "\n$(CYAN)%s$(RESET)\n", substr($$0, 5) }' $(MAKEFILE_LIST)

# ============================================================================
##@ Development
# ============================================================================

.PHONY: fmt
fmt: ## Run go fmt.
	$(GOCMD) fmt ./...

.PHONY: vet
vet: ## Run go vet.
	CGO_ENABLED=$(CGO_ENABLED) GOOS=$(GOOS) GOARCH=$(GOARCH) $(GOCMD) vet ./...

.PHONY: lint
lint: bin/golangci-lint ## Run golangci-lint.
	@echo 'Linting code...'
	@CGO_ENABLED=$(CGO_ENABLED) GOOS=$(GOOS) GOARCH=$(GOARCH) bin/golangci-lint run --timeout 5m

.PHONY: tidy
tidy: ## Run go mod tidy.
	$(GOCMD) mod tidy

bin/golangci-lint: bin/golangci-lint-${GOLANGCI_VERSION}
	@ln -sf golangci-lint-${GOLANGCI_VERSION} bin/golangci-lint

bin/golangci-lint-${GOLANGCI_VERSION}:
	@mkdir -p bin
	curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/main/install.sh | sh -s -- -b bin v$(GOLANGCI_VERSION)
	@mv bin/golangci-lint "$@"

# ============================================================================
##@ Testing
# ============================================================================

.PHONY: test
test: test-unit ## Run unit tests and report coverage summary.
	@echo ""
	@echo "$(CYAN)Coverage Summary:$(RESET)"
	@$(GOCMD) tool cover -func=$(COVERAGE_PROFILE) | tail -1
	@echo ""
	@echo "$(CYAN)Checking coverage threshold ($(COVERAGE_THRESHOLD)%)...$(RESET)"
	@COVERAGE=$$($(GOCMD) tool cover -func=$(COVERAGE_PROFILE) | tail -1 | awk '{print $$3}' | sed 's/%//'); \
	if [ $$(echo "$$COVERAGE < $(COVERAGE_THRESHOLD)" | bc -l) -eq 1 ]; then \
		echo "$(RED)Coverage $$COVERAGE% is below threshold $(COVERAGE_THRESHOLD)%$(RESET)"; \
		exit 1; \
	else \
		echo "$(GREEN)Coverage $$COVERAGE% meets threshold $(COVERAGE_THRESHOLD)%$(RESET)"; \
	fi

.PHONY: test-unit
test-unit: $(COVERAGE_DIR) ## Run unit tests with race detection.
	@echo "$(CYAN)Running unit tests...$(RESET)"
	@$(GOCMD) test ./... \
		-race \
		-cover \
		-coverprofile=$(COVERAGE_PROFILE) \
		-covermode=atomic \
		-count=1

$(COVERAGE_DIR):
	@mkdir -p $(COVERAGE_DIR)

.PHONY: clean-coverage
clean-coverage: ## Clean coverage files.
	@rm -rf $(COVERAGE_DIR)
	@echo "$(GREEN)Coverage files cleaned$(RESET)"

# ============================================================================
##@ Build
# ============================================================================

.PHONY: build
build: fmt vet ## Build the slacktty binary into bin/ (defaults to host OS/arch).
	@echo "$(CYAN)Building $(BINARY) for $(GOOS)/$(GOARCH) (version=$(VERSION), commit=$(COMMIT_HASH))...$(RESET)"
	CGO_ENABLED=$(CGO_ENABLED) GOOS=$(GOOS) GOARCH=$(GOARCH) $(GOCMD) build -ldflags="$(LDFLAGS)" -o bin/$(BINARY) $(CMD_PATH)
	@echo "$(GREEN)Binary built: bin/$(BINARY)$(RESET)"

.PHONY: build-all
build-all: fmt ## Build binaries for linux and darwin (amd64 and arm64) into bin/.
	@echo "$(CYAN)Building $(BINARY) for linux and darwin (version=$(VERSION), commit=$(COMMIT_HASH))...$(RESET)"
	CGO_ENABLED=$(CGO_ENABLED) GOOS=linux  GOARCH=amd64 $(GOCMD) build -ldflags="$(LDFLAGS)" -o bin/$(BINARY)-linux-amd64  $(CMD_PATH)
	CGO_ENABLED=$(CGO_ENABLED) GOOS=linux  GOARCH=arm64 $(GOCMD) build -ldflags="$(LDFLAGS)" -o bin/$(BINARY)-linux-arm64  $(CMD_PATH)
	CGO_ENABLED=$(CGO_ENABLED) GOOS=darwin GOARCH=amd64 $(GOCMD) build -ldflags="$(LDFLAGS)" -o bin/$(BINARY)-darwin-amd64 $(CMD_PATH)
	CGO_ENABLED=$(CGO_ENABLED) GOOS=darwin GOARCH=arm64 $(GOCMD) build -ldflags="$(LDFLAGS)" -o bin/$(BINARY)-darwin-arm64 $(CMD_PATH)
	@echo "$(GREEN)Binaries built in bin/$(RESET)"

.PHONY: run
run: fmt vet ## Run slacktty from source.
	$(GOCMD) run $(CMD_PATH)

.PHONY: clean
clean: clean-coverage ## Clean build artifacts.
	@rm -rf bin/
	@echo "$(GREEN)Build artifacts cleaned$(RESET)"
