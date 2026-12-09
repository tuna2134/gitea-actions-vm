GO      ?= go
BIN     := bin/gitea-actions-vm
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)

.PHONY: all build test vet fmt install clean ui ui-dev serve

all: build

build: $(BIN)

$(BIN): $(shell find cmd internal -name '*.go') go.mod go.sum
	@mkdir -p bin
	$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN) ./cmd/gitea-actions-vm

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w cmd internal

install:
	$(GO) install -trimpath -ldflags '$(LDFLAGS)' ./cmd/gitea-actions-vm

clean:
	rm -rf bin ui/out ui/.next

# Build the statically exported management UI (requires Node.js/npm).
ui:
	cd ui && npm ci --no-audit --no-fund
	cd ui && npm run build

# Next.js development server (points at the Go API on :8080).
ui-dev:
	cd ui && NEXT_PUBLIC_API_BASE=http://127.0.0.1:8080 npm run dev

# Controller + management API/UI in one process.
controller: build
	./$(BIN) run

serve: build
	./$(BIN) serve
