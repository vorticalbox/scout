APP_NAME ?= scout
CMD_DIR  ?= ./cmd/scout

BIN_DIR  ?= ./bin
BIN      ?= $(BIN_DIR)/$(APP_NAME)

DIST_DIR ?= ./dist

GO       ?= go

# Cross-compile matrix (edit/extend as you like)
PLATFORMS ?= \
	darwin/amd64 \
	darwin/arm64 \
	linux/amd64 \
	linux/arm64 \
	windows/amd64 \
	windows/arm64

# Set to 1 if you *need* cgo (cross-compiling with cgo is more complex)
CGO_ENABLED ?= 0

# Optional build metadata (override on CLI if you want)
VERSION ?= dev
COMMIT  ?= unknown
DATE    ?= unknown

# Note: These -X flags only work if you define these vars in package main:
#   var version, commit, date string
LDFLAGS ?= -s -w \
	-X 'main.version=$(VERSION)' \
	-X 'main.commit=$(COMMIT)' \
	-X 'main.date=$(DATE)'

.PHONY: help deps tidy fmt vet test lint build run install clean release dist-clean

help:
	@echo "Targets:"
	@echo "  build      - build local binary to $(BIN)"
	@echo "  release    - cross-compile into $(DIST_DIR)/ for: $(PLATFORMS)"
	@echo "  run        - go run $(CMD_DIR)"
	@echo "  test       - go test ./..."
	@echo "  fmt        - go fmt ./..."
	@echo "  vet        - go vet ./..."
	@echo "  tidy       - go mod tidy"
	@echo "  clean      - remove $(BIN_DIR)"
	@echo "  dist-clean - remove $(DIST_DIR)"

deps:
	$(GO) mod download

tidy:
	$(GO) mod tidy

fmt:
	$(GO) fmt ./...

vet:
	$(GO) vet ./...

test:
	$(GO) test ./...

lint:
	@command -v staticcheck >/dev/null 2>&1 && staticcheck ./... || \
		(echo "staticcheck not installed (optional). Install with:" && \
		 echo "  $(GO) install honnef.co/go/tools/cmd/staticcheck@latest" && \
		 exit 0)

build:
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=$(CGO_ENABLED) $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) $(CMD_DIR)

run:
	$(GO) run $(CMD_DIR)

install:
	$(GO) install $(CMD_DIR)

clean:
	@rm -rf $(BIN_DIR)
	$(GO) clean -testcache

dist-clean:
	@rm -rf $(DIST_DIR)

release:
	@mkdir -p $(DIST_DIR)
	@set -e; \
	for p in $(PLATFORMS); do \
		GOOS=$${p%/*}; GOARCH=$${p#*/}; \
		EXT=""; \
		if [ "$$GOOS" = "windows" ]; then EXT=".exe"; fi; \
		OUT="$(DIST_DIR)/$(APP_NAME)_$${GOOS}_$${GOARCH}$${EXT}"; \
		echo "==> building $$GOOS/$$GOARCH -> $$OUT"; \
		CGO_ENABLED=$(CGO_ENABLED) GOOS=$$GOOS GOARCH=$$GOARCH \
			$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o "$$OUT" $(CMD_DIR); \
	done
	@echo "Done. Artifacts in $(DIST_DIR)/"
