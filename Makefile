SHELL := /usr/bin/env bash
.DEFAULT_GOAL := check

MODULE := github.com/fengwk/chrome-hub
BIN_DIR := bin

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
BUILT   ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")

LDFLAGS := -s -w \
	-X $(MODULE)/internal/buildinfo.Version=$(VERSION) \
	-X $(MODULE)/internal/buildinfo.Commit=$(COMMIT) \
	-X $(MODULE)/internal/buildinfo.BuiltAt=$(BUILT)

.PHONY: build test test-skill vet staticcheck fmt fmt-check check clean

build:
	@mkdir -p $(BIN_DIR)
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/chrome-hub-server ./cmd/chrome-hub-server
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/chrome-hub-cli ./cmd/chrome-hub-cli

test:
	go test -race -count=1 ./...

test-skill:
	bash scripts/test-install-skill.sh

vet:
	go vet ./...

staticcheck:
	@if command -v staticcheck >/dev/null 2>&1; then \
		staticcheck ./...; \
	else \
		echo "staticcheck not installed; install with: go install honnef.co/go/tools/cmd/staticcheck@v0.8.2" >&2; \
		exit 1; \
	fi

fmt:
	gofmt -w .

fmt-check:
	@unformatted="$$(gofmt -l .)"; \
	if [ -n "$$unformatted" ]; then \
		echo "Unformatted Go files:"; \
		echo "$$unformatted"; \
		exit 1; \
	fi

check: fmt-check vet staticcheck test test-skill build

clean:
	rm -rf $(BIN_DIR) coverage.out
