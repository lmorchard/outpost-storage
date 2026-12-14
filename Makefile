BINARY  := outpost-storage
PKG     := ./...
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)

# GOFLAGS is intentionally unset; targets are plain and portable.

.PHONY: help
help:
	@echo "targets: fmt vet test build check clean"

.PHONY: fmt
fmt:
	gofmt -l -w .

.PHONY: vet
vet:
	go vet $(PKG)

.PHONY: test
test:
	go test $(PKG)

.PHONY: build
build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/outpost-storage

# check is the gate CI runs. It fails on unformatted files rather than fixing
# them, so a dirty tree is caught instead of silently rewritten.
.PHONY: check
check:
	@test -z "$$(gofmt -l .)" || { echo "gofmt found unformatted files:"; gofmt -l .; exit 1; }
	go vet $(PKG)
	go test $(PKG)
	go build -trimpath -ldflags "$(LDFLAGS)" -o /dev/null ./cmd/outpost-storage

.PHONY: clean
clean:
	rm -f $(BINARY)
