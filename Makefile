.PHONY: build ui gen dev test vet clean release

VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.2.0-dev)
PLATFORMS ?= linux/amd64 linux/arm64 linux/arm/v7 darwin/amd64 darwin/arm64
LDFLAGS   := -s -w -X github.com/DragonSecurity/komposer/internal/api.Version=$(VERSION)

# The binary embeds web/dist, so build the UI first.
build: ui
	go build -trimpath -ldflags '$(LDFLAGS)' -o bin/komposer ./cmd/komposer

# Cross-compile one static binary per platform into dist/, plus checksums.
# Pure Go (no cgo), so no cross toolchains are needed. The UI is built once
# and embedded in every binary.
release: ui
	@rm -rf dist && mkdir -p dist
	@set -e; for p in $(PLATFORMS); do \
		os=$${p%%/*}; rest=$${p#*/}; arch=$${rest%%/*}; \
		variant=""; if [ "$$rest" != "$$arch" ]; then variant=$${rest#*/}; fi; \
		out=dist/komposer_$(VERSION)_$${os}_$${arch}$${variant}; \
		echo "  $$out"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch GOARM=$${variant#v} \
			go build -trimpath -ldflags '$(LDFLAGS)' -o $$out ./cmd/komposer; \
	done
	@cd dist && shasum -a 256 komposer_* > SHA256SUMS

ui:
	cd ui && npm ci && npm run build

# Regenerate the TypeScript API types from the Go handlers.
gen:
	cd ui && npm run gen

# Run the API on :8080 and Vite on :5173 (which proxies /api to it).
dev:
	@echo "API: go run ./cmd/komposer   UI: cd ui && npm run dev"
	@(go run ./cmd/komposer & cd ui && npm run dev; kill %1)

test:
	go test ./...

vet:
	go vet ./...
	cd ui && npx tsc -b

clean:
	rm -rf bin dist web/dist/assets web/dist/index.html
