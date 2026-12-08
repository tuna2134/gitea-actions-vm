GO      ?= go
BIN     := bin/gitea-actions-vm
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)

.PHONY: all build test vet fmt install clean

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
	rm -rf bin
