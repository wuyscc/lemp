# meow-lemp — rewrite plan

## Context
A web panel for the bash LEMP installer (`/etc/lemp/env.json` describes distro, nginx dir, PHP versions, DB engine). Existing scaffold (chi + plain Svelte + sqlite auth, ~800 lines) is **discarded** per decision; rewrite on Fiber v3 + SvelteKit. Privileged ops go through a separate root helper; the panel itself stays unprivileged.

Decisions: rewrite from scratch · unprivileged panel + root helper · v1 scope = vhosts, databases, certificates, PHP config + dashboard/services/logs, backups, cron, file manager, security (audit log, TOTP, API tokens, basic auth, open_basedir, fail2ban status).

## Architecture
```
browser ──HTTPS──> nginx ──> panel (fiber v3, user meow-panel, 127.0.0.1:8443)
                                  │ unix socket /run/lemp/helper.sock (SO_PEERCRED check)
                                  ▼
                      lemp-helper (root, one binary, `meow-panel helper` subcommand)
                      whitelisted typed actions only: nginx.write_vhost, nginx.test_reload,
                      db.exec, cert.issue, php.write_pool, svc.control, cron.write, fs.* (jailed)
```
- Single Go module, one binary, two subcommands (`serve`, `helper`). SvelteKit built with `adapter-static` (SPA, `ssr=false`) and `go:embed`ded.
- Helper takes **typed requests, never shell strings**; validates every argument again (domain regex, path jail under `sites_root`, identifier allowlist); writes configs atomically, runs `nginx -t` before reload and rolls back on failure.
- State in sqlite (modernc, pure Go): users, sessions, api tokens, audit log, sites, backup jobs.

## Backend layout (Go, `github.com/gofiber/fiber/v3`)
```
cmd/meow-panel/        main: serve | helper
internal/config, env/  env.json loader (reuse idea from old env pkg)
internal/http/         router, middleware (requestid, recover, secure headers, CSRF header, rate-limit, auth, audit)
internal/http/v1/      handlers per module: auth, sites, databases, certs, php, services, logs, backups, cron, files, security, system
internal/api/          envelope, pagination/query parsing, validator glue
internal/helper/       server + client + action definitions (shared structs)
internal/store/        sqlite + migrations
internal/{vhost,dbadmin,acme,phpcfg,backup}/  domain logic + nginx/php templates (text/template)
```
**API conventions** (`/api/v1`)
- Envelope: `{ "data": ..., "meta": {page, per_page, total, total_pages}, "error": null }`; errors `{ "data": null, "error": {code, message, fields:[{field,message}]} }`. One `api.OK/Err` helper; one Fiber `ErrorHandler`.
- Request: `go-playground/validator/v10` on bound structs; field errors mapped to the envelope (422).
- Lists: `?page=&per_page=&q=&sort=-created_at&filter[status]=`; parsed once into a `ListQuery` struct with allowlisted sort/filter columns.
- Versioning via route group `/api/v1`; OpenAPI spec served at `/api/v1/openapi.json` (hand-maintained, checked in CI against routes).
- Auth: session cookie (HttpOnly, Secure, SameSite=Strict) + `X-Requested-With` CSRF guard; bearer API tokens for scripts; TOTP optional; login lockout.

Resources (all CRUD + paginated list unless noted): `sites` (vhost, php version, root, SSL, redirects, rate limits, basic auth), `databases` + `db-users` (+ grants, import/export), `certificates` (Let's Encrypt via ACME HTTP-01 using lego or certbot, upload custom, auto-renew, expiry), `php` (versions, php.ini overrides, FPM pool tuning, extensions list, per-site pool, open_basedir), `services` (status/start/stop/reload), `logs` (tail/search, SSE stream), `backups` (jobs, runs, restore, local + S3/SFTP), `cron`, `files` (jailed browser/editor/upload), `security` (audit log, 2FA, tokens, fail2ban/firewall status), `system` (metrics, env).

## Frontend (SvelteKit + shadcn-svelte + lucide-svelte)
- `web/`: SvelteKit 2 / Svelte 5, Tailwind v4, `shadcn-svelte`, `lucide-svelte`, `zod` + `sveltekit-superforms` (zod adapter), TanStack-style fetch wrapper `lib/api.ts` that unwraps the envelope and maps `fields` errors into forms. Zod schemas in `lib/schemas/*` mirror backend validator rules.
- Routes: `/login`, `/` dashboard, `/sites`, `/sites/[id]` (tabs: general, PHP, SSL, nginx, logs, backups, cron, files), `/databases`, `/certificates`, `/php`, `/services`, `/backups`, `/cron`, `/files`, `/security`, `/settings`.
- **Theming**: CSS variables; mode = light/dark/system (`mode-watcher`), plus color schemes via `data-scheme` attribute (indigo default, emerald, amber, rose, slate); persisted in localStorage, applied pre-hydration in `app.html` to avoid flash.
- **Design (from the reference screenshot, a dashboard with boxed top tabs)**: terminal-flavoured, sharp edges (radius 0–2px override of shadcn tokens), 1px bordered panels on neutral charcoal (dark `#1c1c1c`, cards `#242424`, borders `#363636`) / light `#f6f6f4`, **IBM Plex Mono** everywhere (self-hosted woff2, 400/500/600), **copper accent** `#d4833f` (default scheme `copper`; indigo, emerald, amber, rose, slate stay selectable). Top bar made of boxed cells separated by 1px borders: logo cell, tab cells (active = inverted light fill), icon-button cells (search/command palette, theme, settings, logout) and a filled primary-action cell (`+ ADD`) at the far right. Content: page header (big title, muted subtitle, accent `Open … →` link), segmented sub-tabs, stat-card grid with joined borders (uppercase label, icon chip top-right, big mono numeral + small unit, muted caption, thin accent `Meter`), section panels with uppercase header bar and count/link at right, bordered `Chip` tags, status badges (square dot + label). Uppercase tracking on tab bar, card labels, section headers and buttons; sentence case for content. Motion: none except state feedback. Responsive: tab bar collapses to a menu < 768px; tables become stacked rows.

## More ideas worth considering (not yet in scope)
Site templates (WordPress/Laravel/static one-click), staging clone, WAF/ModSecurity toggles, per-site resource limits (cgroups), DNS check before cert issue, uptime monitor + notifications (email/Telegram/webhook), multi-user roles (admin/read-only), CLI `meow-panelctl`, update checker for the panel, i18n.

## Global Constraints
- Go 1.27, `github.com/gofiber/fiber/v3` v3.7.0, module `meow-panel`. Pure-Go deps only (no cgo): `modernc.org/sqlite`.
- Every API route lives under `/api/v1`, returns `api.Envelope` (see `internal/api`), uses `api.Bind[T]` for bodies and `api.ParseList` for lists. Never write ad-hoc JSON.
- No shell strings anywhere: `exec.Command` with argv only; all identifiers (domains, db names, paths) validated by allowlist regex before use.
- Frontend: SvelteKit (Svelte 5, `adapter-static`, SPA), shadcn-svelte, lucide-svelte, zod, IBM Plex Mono self-hosted; style per the Design paragraph above.
- TDD for Go logic; `go vet ./... && go test ./...` and (frontend) `pnpm check && pnpm build` must pass before each commit.
- Already done: `internal/api` (envelope, ListQuery, Bind), `internal/server` (Fiber app, `/api/v1/health`), `cmd/meow-panel/main.go`. Old scaffold (chi) was discarded; `testdata/env.json` is the env.json shape to support.

## Tasks

### Task 1: Store and auth backend  _(done)_
Create `internal/store` (modernc sqlite, WAL, embedded SQL migrations, `Open(path)`), `internal/env` (load `/etc/lemp/env.json`; shape as `testdata/env.json`: family debian|rhel, nginx_conf_dir, sites_root, web_user, php[{ver,fpm_service,...}], db{engine,service}), and `internal/auth` (users table, argon2id via `golang.org/x/crypto/argon2`, random session tokens stored hashed (sha256), 12h TTL, login lockout after 5 failures per IP+user for 15 min, first-run admin creation printed once to stdout, `must_change` flag). Add Fiber handlers in `internal/server`: `POST /api/v1/auth/login`, `POST /auth/logout`, `GET /auth/me`, `POST /auth/password`, plus `requireAuth` middleware (cookie `lemp_session` HttpOnly Secure SameSite=Strict) and a CSRF guard requiring header `X-Requested-With: meow-panel` on non-GET. `GET /api/v1/system/env` (auth) returns os/family/db/php versions. Wire into `cmd/meow-panel` (`serve -listen -data -env` flags). Tests: hashing, session expiry, lockout, handlers via `app.Test`.

### Task 2: SvelteKit shell, theme system, login  _(done)_
Create `web/` SvelteKit app (pnpm, Svelte 5, Tailwind v4, adapter-static SPA with fallback `index.html`, `ssr=false`), init shadcn-svelte, lucide-svelte, zod, sveltekit-superforms, mode-watcher. Self-host IBM Plex Mono (400/500/600) as the only font. Theme: CSS variables, mode light/dark/system plus color schemes via `data-scheme` (indigo default, emerald, amber, rose, slate), persisted in localStorage and applied pre-hydration in `app.html`; radius 0-2px override; dark `#0a0a0c`, light `#f6f6f4`, 1px bordered panels. Layout: top tab-bar nav (uppercase tracked tab labels, active tab filled), header with theme/scheme switcher, collapses to a menu <768px. `lib/api.ts` fetch wrapper (adds `X-Requested-With`, unwraps envelope, throws typed `ApiError` with `fields`). Pages: `/login` (zod form calling `/api/v1/auth/login`), `/` placeholder dashboard, auth guard redirecting to `/login`. `web/embed.go` embeds `web/build`; `internal/server` serves it with SPA fallback for non-`/api` paths. Verify `pnpm check && pnpm build`, `go build ./...`.

### Task 3: Root helper daemon  _(done)_
Create `internal/helper`: typed request/response structs, unix-socket server (`/run/lemp/helper.sock`, mode 0660, group meow-panel, SO_PEERCRED uid check), client used by the panel, and `meow-panel helper` subcommand. Action registry with per-action validation; implement first actions `svc.control` (start|stop|restart|reload|status for allowlisted units from env.json), `nginx.test_reload`, and `fs.write_atomic` (path jailed under allowed roots, rejects symlink escapes). Executor is an interface so tests use a fake. Tests: validation, jail escape attempts, unknown action, peer-cred rejection.

### Task 4: Sites (vhosts) and PHP config  _(done)_
Backend + UI. `sites` table; nginx vhost + PHP-FPM pool templates (`text/template`, golden-file tests) for debian and rhel layouts; helper actions `nginx.write_vhost` (write, `nginx -t`, reload, roll back on failure) and `php.write_pool`/`php.write_ini`. API: CRUD `/api/v1/sites` (paginated, `q`, sort), per-site php version, root, redirects, basic auth, open_basedir; `/api/v1/php` (versions, ini overrides, pool tuning). UI pages `/sites`, `/sites/[id]`, `/php` with zod schemas mirroring validator rules.

### Task 5: Databases  _(done)_
Helper action `db.exec` (MariaDB/MySQL via socket, parameterised identifiers via strict allowlist quoting). API: `/api/v1/databases`, `/db-users` with grants, import/export (streamed). UI `/databases`.

### Task 6: Certificates
ACME HTTP-01 (superseded by Task 12a: certbot instead of lego), custom cert upload, expiry tracking, auto-renew scheduler, helper action `cert.install`. API `/api/v1/certificates`. UI `/certificates`. Test against pebble where available, otherwise unit tests with a fake ACME client.

### Task 7: Dashboard, services, logs
`/api/v1/system/metrics` (CPU/RAM/disk/load via /proc and syscall, no cgo), `/api/v1/services`, `/api/v1/logs` (tail/search, SSE stream, allowlisted log files). UI dashboard with big mono numerals, services table with status badges, log viewer.

### Task 8: Backups, cron, file manager
Cron and jailed file manager: **done**. Backups (decided):
- **Execution:** root helper creates archives (tar + zstd + db dump) into `/var/backups/lemp` (root 0700); the panel only schedules, lists and triggers. Archives never pass through the panel process.
- **Contents:** per site, one archive with the site files and a dump of the DBs linked to that site. Optional `age` passphrase encryption (required for remote targets).
- **Targets:** local, S3-compatible, SFTP. Credentials stored encrypted in sqlite. Build local + target interface first (8b), then S3 and SFTP (8c, done: uploads run in the root helper, SFTP host keys are pinned, encryption is required for remote jobs).
- **Schedule/retention:** panel in-process scheduler (same pattern as the cert renewer), per-job schedule, keep-last-N and max-age days, run history with status; restore of files and/or DB.
- API + UI `/backups`.

### Task 9: Security
Audit log (all mutating requests, paginated `/api/v1/security/audit`), TOTP 2FA (RFC 6238, recovery codes), API bearer tokens (hashed, scoped, revocable), fail2ban/firewall status read-only. UI `/security`.

### Task 10: Packaging  _(done)_
systemd units for panel (user meow-panel, sandboxed) and helper (root), `deploy/` files, README with install/usage, `Makefile` (build web then Go), openapi.json served at `/api/v1/openapi.json`.

### Task 11: Restyle to the reference look (do first; unblocks Task 6–9 UIs)
Tokens in `web/src/routes/layout.css` (charcoal dark, copper default scheme, keep other schemes; `app.html` pre-hydration default `copper`). Rebuild the top bar in `+layout.svelte` as boxed cells with inverted active tab, icon cells and a primary `+ ADD` cell. Add shared components `PageHeader`, `StatCard`, `Meter`, `Panel`, `SegTabs`, `Chip` under `web/src/lib/components/`; restyle the dashboard `/` as stat grid + Services / Certificates / Needs attention / Recent activity panels (data from Task 7/9 endpoints, placeholders until then). API untouched. Verify `pnpm check && pnpm build`, accent contrast >= 4.5:1 in all schemes/modes.

### Task 12a: Adopt the installer's layout  _(done)_
Decision: the panel adopts `../init`'s conventions instead of its own `lemp-sites` dir (which the installer never included). Vhosts are written to `<nginx>/conf.d/DOMAIN.conf` with the installer's header plus a `# managed-by: meow-meow-panel` line; the helper refuses to touch a vhost it does not own (`conflict`), except an installer vhost the user imported. `site.scan` + `GET /sites/importable` + `POST /sites/import` + the import banner on `/sites` adopt installer sites without rewriting them until their first save. Certificates: certbot is the only ACME client (lego removed): `certbot certonly --webroot` via the helper, certificates read from `/etc/letsencrypt/live`, renewals by certbot (timer plus the panel scheduler calling `certbot renew`). Sites API gained `ssl` and `imported`. Contract: `docs/INIT-CONTRACT.md`.

### Task 12: Installer parity (wraps the init `meow` CLI)
12b (Tools) is **done**: helper actions `tools.run|status|list` (fixed tool enum, typed validated args, argv by `meow` only, minimal env, one job at a time, 30 min, in-memory output with offsets and secret masking, generated credentials surfaced once from the credentials file), `/api/v1/tools` (session-only), `/tools` and `/tools/jobs/[id]`, site presets on `/sites` (WordPress/Laravel run the installer instead of the panel create, then import). Contract: `docs/INIT-CONTRACT.md`. Original scope:

Typed helper actions that exec `meow` by argv only (never shell strings): `wp install`, `laravel new`, `pma install`, `php set` (key allowlist from init), `tune --show`, `status`, `verify`. UI: site-creation presets (static/php/wordpress/laravel) and a Tools tab. Do not reimplement init logic; reuse its validation rules. Cert handling is decided in Task 12a (certbot only).

### Task 13: Uptime and alerts  _(done)_
In-process scheduler (`internal/server/monitor.go`, 60 s default) checking helper reachability, allowlisted services, `sites_root` disk %, certificate expiry and an opt-in HTTP probe per site (`sites.monitor`, `monitor_path`; own registered domain only, same-host redirects, TLS errors count). `check_state` + `incidents` with N-consecutive-failure hysteresis, per-check cooldown, a global 20/hour limit and recovery notices; fixed-template messages. Channels (`internal/server/notify.go`): email (SMTP, STARTTLS or TLS, verified), Telegram, webhook (https, optional HMAC), secrets sealed, session-only writes, test endpoint. API `/api/v1/monitoring/*`; UI `/monitoring` (Status, Channels, Settings tabs, in the More menu) instead of `/settings/notifications`; Sites > General toggle; dashboard "Needs attention" lists open incidents. Memory and load checks were left out.

### Task 14: Command palette and search
`Ctrl/Cmd-K` plus the top-bar search cell; `GET /api/v1/search?q=` (uses `ListQuery`) over sites, databases, certificates, routes and actions.

## Notes
- The panel sits behind nginx basic auth (from `meow panel install`) and its own login; document the two prompts in the README.
