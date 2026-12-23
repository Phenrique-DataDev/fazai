GO ?= go
# One set of build flags for every target: -trimpath is part of Go's cache key, so vet, test and
# build share the cached gotk4 objects instead of compiling them twice (issue #1).
export GOFLAGS += -trimpath
# The oldest macOS fazai supports, as in scripts/macos/build.sh. Other systems ignore it.
export MACOSX_DEPLOYMENT_TARGET ?= 14.0
PKGS := ./...
RACE_PKGS := ./internal/core/... ./internal/ipc/... ./internal/takeover/... ./internal/orchestrator/... ./internal/agent/... ./internal/hexapi/... ./internal/tools/... ./internal/mcp/... ./internal/desktop/atspi/... ./internal/desktop/ax/... ./internal/desktop/macos/... ./internal/health/... ./internal/desktop/wayland/... ./internal/browser/...

.PHONY: check fmt vet cross test race build run-demo js

check: fmt vet cross test race build

fmt:
	@out=$$(gofmt -l cmd internal); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

vet:
	$(GO) vet $(PKGS)

# Windows and macOS share most packages with Linux, so a change here must still compile there.
# Pure Go (no cgo): it needs neither toolchain, and it keeps the exported GOFLAGS above.
cross:
	GOOS=windows CGO_ENABLED=0 $(GO) vet $(PKGS)
	GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 $(GO) vet $(PKGS)

test:
	$(GO) test -count=1 $(PKGS)

race:
	@pats=""; for p in $(RACE_PKGS); do if [ -d "$${p%/...}" ]; then pats="$$pats $$p"; fi; done; \
	pk=$$($(GO) list $$pats) || exit 1; \
	if [ -z "$$pk" ]; then echo "race: no packages"; exit 1; fi; \
	CGO_ENABLED=1 $(GO) test -race -count=1 $$pk

build:
	$(GO) build -ldflags "-s -w -X main.version=$$(git describe --tags --always --dirty 2>/dev/null || echo dev)" -o bin/fazai ./cmd/fazai

run-demo: build
	./bin/fazai --demo

# The browser extension's unit tests (pure Node, no browser).
js:
	node --test extension/*.test.js
