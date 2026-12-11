# AgentLog Makefile — Go stdlib toolchain + Podman/Docker.

GO          ?= go
ENGINE      ?= $(shell command -v podman >/dev/null 2>&1 && echo podman || echo docker)
REGISTRY    ?= registry.example.local:5000
IMAGE_NAME  ?= agentlog-server
TAG         ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
IMAGE       ?= $(REGISTRY)/$(IMAGE_NAME)
COMMIT      ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
LDFLAGS     := -s -w -X main.version=$(TAG) -X main.commit=$(COMMIT)
BIN_DIR     ?= bin
DATA_DIR    ?= ./data

.PHONY: all build build-server build-edge test test-race vet fmt run-server container-build container-push clean help

all: build

help: ## Show targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  %-18s %s\n", $$1, $$2}'

build: build-server build-edge ## Build server and edge binaries into ./bin

build-server: ## Build static agentlog-server
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/agentlog-server ./cmd/agentlog-server

build-edge: ## Build static agentlog edge CLI
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/agentlog ./cmd/agentlog

test: ## Run unit tests
	$(GO) test ./...

test-race: ## Run tests with the race detector
	$(GO) test -race ./...

vet: ## go vet
	$(GO) vet ./...

fmt: ## gofmt
	gofmt -s -w .

run-server: ## Run the server locally (data in ./data)
	mkdir -p $(DATA_DIR)
	AGENTLOG_DATA_DIR=$(DATA_DIR) AGENTLOG_LISTEN_ADDR=$${AGENTLOG_LISTEN_ADDR:-127.0.0.1:8080} \
		$(GO) run ./cmd/agentlog-server

container-build: ## Build the server image (REGISTRY, TAG overridable)
	$(ENGINE) build -f Containerfile \
		--build-arg VERSION=$(TAG) --build-arg COMMIT=$(COMMIT) \
		-t $(IMAGE):$(TAG) -t $(IMAGE):latest .

container-push: container-build ## Push image to $(REGISTRY)
	$(ENGINE) push $(IMAGE):$(TAG)
	$(ENGINE) push $(IMAGE):latest

clean: ## Remove build outputs
	rm -rf $(BIN_DIR) dist
