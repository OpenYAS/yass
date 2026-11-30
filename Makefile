# YASS — Yandex Station SDK
BINARY := yassd
PKG := ./cmd/yassd
BIN_DIR := bin

GO := go
GOFMT ?= gofmt

.PHONY: all build test vet fmt fmt-check cross clean

all: fmt-check vet test build

build:
	$(GO) build -o $(BIN_DIR)/$(BINARY) $(PKG)

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

# fmt deliberately edits files; fmt-check is read-only and fails both on
# unformatted files and on formatter errors (including a missing formatter).
fmt:
	$(GOFMT) -w .

fmt-check:
	@files="$$($(GOFMT) -l .)" || exit $$?; \
	if [ -n "$$files" ]; then printf '%s\n' "$$files"; exit 1; fi

# Pure-Go cross builds. -race requires cgo and is not part of CI targets.
cross:
	GOOS=linux GOARCH=arm GOARM=7  $(GO) build -o $(BIN_DIR)/$(BINARY)-linux-arm ./cmd/yassd
	GOOS=linux GOARCH=arm64        $(GO) build -o $(BIN_DIR)/$(BINARY)-linux-arm64 ./cmd/yassd
	GOOS=linux GOARCH=arm64        $(GO) build -o $(BIN_DIR)/hil-test-linux-arm64 ./cmd/hil-test
	GOOS=linux GOARCH=amd64        $(GO) build -o $(BIN_DIR)/$(BINARY)-linux-amd64 ./cmd/yassd

clean:
	rm -rf $(BIN_DIR)
