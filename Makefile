ARCHES := amd64 arm64

.PHONY: release clean web dev dev-api dev-web depguard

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

release: web
	rm -rf dist
	mkdir -p dist
	set -e; for a in $(ARCHES); do \
		d=dist/linux-$$a; mkdir -p $$d; \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$a go build -trimpath -ldflags "-s -w" -o $$d/lemp-panel ./cmd/lemp-panel; \
		tar -czf dist/lemp-panel-linux-$$a.tar.gz -C $$d lemp-panel; \
		(cd dist && if command -v sha256sum >/dev/null; then sha256sum lemp-panel-linux-$$a.tar.gz; else shasum -a 256 lemp-panel-linux-$$a.tar.gz; fi) > dist/lemp-panel-linux-$$a.tar.gz.sha256; \
		rm -rf $$d; \
	done

clean:
	rm -rf dist .dev

depguard:
	go test -count=1 ./internal/cli -run TestNoPanelDeps
