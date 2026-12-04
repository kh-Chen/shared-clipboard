VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
BIN := shared-clipboard

.PHONY: all web build test run clean

all: build

web:
	cd web && npm ci && npm run build

build: web
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $(BIN) ./cmd/shared-clipboard

test:
	go vet ./...
	go test ./...
	cd web && npm test

run: build
	./$(BIN) serve -config config.example.yaml

clean:
	rm -rf $(BIN) data web/node_modules
	find internal/webui/dist -mindepth 1 ! -name .gitkeep -delete
