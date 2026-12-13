.PHONY: web build test lint clean

VERSION ?= v0.1.0
LDFLAGS := -s -w -X main.version=$(VERSION)

web:
	cd web && npm ci && npm run build

build: web
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o bin/pantheond ./cmd/pantheond
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o bin/pantheon ./cmd/pantheon

test:
	go vet ./...
	go test -race ./...

lint:
	go vet ./...
	helm lint charts/pantheon

clean:
	rm -rf bin
