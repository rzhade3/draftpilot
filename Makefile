# DraftPilot convenience targets.
#
# These are thin wrappers around the Go tooling in server-go/. The actual
# install logic (manifest generation, per-OS/browser registration, model
# config scaffolding) lives in `server-go/cmd/installhost` because it needs
# real, cross-platform logic that Make can't portably express (notably the
# Windows registry). Run `make help` for the list of targets.

SERVER_DIR := server-go
BIN        := $(SERVER_DIR)/bin/draftpilot-host

.DEFAULT_GOAL := help
.PHONY: help install build run test fmt vet clean

help: ## Show this help
	@grep -hE '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) \
		| sort \
		| awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-10s\033[0m %s\n", $$1, $$2}'

install: ## Build the host and register it as a native messaging host (run after pulling changes)
	cd $(SERVER_DIR) && go run ./cmd/installhost

build: ## Compile the native messaging host binary to server-go/bin/
	cd $(SERVER_DIR) && go build -o bin/draftpilot-host .

run: build ## Build and run the host directly (for manual/framed-stdin testing)
	./$(BIN)

test: ## Run the Go test suite
	cd $(SERVER_DIR) && go test ./...

fmt: ## Format all Go sources
	cd $(SERVER_DIR) && gofmt -w .

vet: ## Run go vet
	cd $(SERVER_DIR) && go vet ./...

clean: ## Remove build artifacts
	rm -rf $(SERVER_DIR)/bin
