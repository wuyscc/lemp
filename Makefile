ARCHES := amd64 arm64

.PHONY: release release-cli release-full clean web dev dev-api dev-web depguard

# dev: Go API (air, rebuilds on change) on :8443 + Vite (HMR) on :5173 proxying /api to it.
dev:
	$(MAKE) -j2 dev-api dev-web

dev-api:
	@command -v air >/dev/null || { echo "install air: go install github.com/air-verse/air@latest"; exit 1; }
	mkdir -p .dev/data
	air -c .air.toml

dev-web:
	cd web && pnpm install && pnpm dev

web:
	cd web && pnpm install --frozen-lockfile && pnpm build

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS = -s -w -X meow/internal/core/buildinfo.Version=$(VERSION)
GOBUILD = CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)"

release: release-cli release-full

# meowlemp-cli: only the meow binary.
release-cli:
	mkdir -p dist
	set -e; for a in $(ARCHES); do \
		d=dist/cli-$$a; rm -rf $$d; mkdir -p $$d; \
		GOARCH=$$a $(GOBUILD) -o $$d/meow ./cmd/meow; \
		COPYFILE_DISABLE=1 tar -czf dist/meowlemp-cli-linux-$$a.tar.gz -C $$d meow; \
		(cd dist && if command -v sha256sum >/dev/null; then sha256sum meowlemp-cli-linux-$$a.tar.gz; else shasum -a 256 meowlemp-cli-linux-$$a.tar.gz; fi) > dist/meowlemp-cli-linux-$$a.tar.gz.sha256; \
		rm -rf $$d; \
	done

# meowlemp: meow + meow-panel (embeds the built web UI).
release-full: web
	mkdir -p dist
	set -e; for a in $(ARCHES); do \
		d=dist/full-$$a; rm -rf $$d; mkdir -p $$d; \
		GOARCH=$$a $(GOBUILD) -o $$d/meow ./cmd/meow; \
		GOARCH=$$a $(GOBUILD) -o $$d/meow-panel ./cmd/meow-panel; \
		COPYFILE_DISABLE=1 tar -czf dist/meowlemp-linux-$$a.tar.gz -C $$d meow meow-panel; \
		(cd dist && if command -v sha256sum >/dev/null; then sha256sum meowlemp-linux-$$a.tar.gz; else shasum -a 256 meowlemp-linux-$$a.tar.gz; fi) > dist/meowlemp-linux-$$a.tar.gz.sha256; \
		rm -rf $$d; \
	done

clean:
	rm -rf dist .dev

depguard:
	go test -count=1 ./internal/cli -run "TestNoPanelDeps|TestNoCoreForbiddenDeps|TestServerNoHelperDaemonDeps"
