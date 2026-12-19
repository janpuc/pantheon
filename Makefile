.PHONY: web build test lint clean

VERSION ?= v0.1.0
LDFLAGS := -s -w -X main.version=$(VERSION)

# The CLI build drops the Bubble Tea background colour probe with a Go overlay.
# See scripts/go-overlay.sh and build/overlay/bubbletea_tea_init.go.
OVERLAY_DIR := $(CURDIR)/bin/overlay
OVERLAY = $(shell ./scripts/go-overlay.sh)

web:
	cd web && npm ci && npm run build

build: web
	mkdir -p bin
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o bin/pantheond ./cmd/pantheond
	GOWORK="$(OVERLAY_DIR)/go.work" CGO_ENABLED=0 go build -overlay="$(OVERLAY)" -ldflags "$(LDFLAGS)" -o bin/pantheon ./cmd/pantheon

test:
	go vet ./...
	go test ./...

test-e2e:
	go test -race -tags e2e ./...
	./scripts/go-overlay.sh > /dev/null

lint:
	go vet ./...
	helm lint charts/pantheon

clean:
	rm -rf bin
