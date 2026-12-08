# Isolation as the Only Mode Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every site, made from the CLI or the panel, gets its own user, PHP pool and `/meow/<domain>/`; the old shared mode is gone.

**Architecture:** The panel helper reuses `core/isolation` and `core/stack/site`, so there is one registry, one path layout and one removal path. The only work that leaves the helper's sandbox is creating and deleting an account, run as a transient unit with `systemd-run`. The panel switches first, then the old CLI mode is deleted, then phpMyAdmin moves to its own domain.

**Tech Stack:** Go (cobra, fiber, SQLite), systemd, nginx, PHP-FPM, SvelteKit / Svelte 5 with shadcn-svelte.

**Spec:** `docs/superpowers/specs/2026-12-08-isolation-default-design.md` (builds on `2026-12-08-site-isolation-design.md`)

## Global Constraints

- No upgrade path from an earlier install: delete old-mode code, do not migrate it.
- Site tree is `/meow/<domain>/`. `public_html` is `<user>:meow-web`, dirs `2750`, files `0640`. Pool file `meow-<domain>.conf`, socket `meow-<id>-<XY>.sock`.
- Paths, users and ids come from the registry (`isolation.RegistryAt`, `isolation.PathsFor`). The helper takes only a domain and an optional username from the panel.
- Root never follows a symlink inside a directory a site user can write to.
- Do not loosen the helper unit beyond adding `/meow`, `/etc/logrotate.d` and `/var/lib/meow-lemp/acme` to `ReadWritePaths`.
- Web UI: use a shadcn-svelte component where one fits before writing a new one.
- Commits follow `AGENTS.md`. Never create tags.
- **Every task ends green on macOS and Linux**: `go test ./...` locally, plus the Linux run below; `staticcheck ./...` clean.

```bash
docker run --rm -v "$PWD:/src:ro" golang:1.27.4 sh -c 'useradd -m ci && cp -r /src /home/ci/src && chown -R ci /home/ci/src && su ci -c "export PATH=/usr/local/go/bin:\$PATH HOME=/home/ci GOPATH=/home/ci/go; cd /home/ci/src && go test ./... && go install honnef.co/go/tools/cmd/staticcheck@latest && /home/ci/go/bin/staticcheck ./..."'
```

## Review Focus

1. A domain is deleted and added again while its files are still in `public_html`: expect a clear refusal naming the folder, nothing half-created, and the same domain addable once the folder is emptied (test in Task 3).
2. A site's PHP replaces `logs/php/error.log` with a symlink to `/etc/shadow`, then someone opens it in the panel log viewer: expect no content from the target (Task 6).
3. A file uploaded, edited or restored through the panel must still be served and writable by the site: owner site user, group `meow-web`, never the site's own group (Task 5).
4. `meow site remove` on a panel-made site, including a disabled one with no vhost: expect account, pool, panel cron file and logrotate gone, and no PHP-FPM version left unable to start (Task 3).
5. A certificate is issued or renewed for a site with basic auth on: the ACME challenge must answer without a password (Task 7).

## File map

| File | Responsibility after this plan |
|---|---|
| `internal/core/isolation/remote.go` (new) | Create and delete accounts through `systemd-run` |
| `internal/cli/isolation.go` | `status`, plus hidden `account add\|remove` |
| `internal/core/stack/site/isolated.go` | `Prepare`, `Release`, exported pool, socket and logrotate helpers |
| `internal/panel/helper/site_account.go` (new) | `site.create` and `site.remove` actions |
| `internal/panel/helper/{sites,files,backup,cron,logs,certs,vhosts}.go` | Resolve everything through the registry |
| `internal/panel/helper/siteuser.go` | Deleted |
| `internal/core/stack/pma/pma.go`, `templates/pma-vhost.conf` (new) | phpMyAdmin on its own domain |

---

# Part 1: Panel and helper

After this part the panel makes only isolated sites, on a server where `meow isolation enable` has run.

### Task 1: Accounts from inside the sandbox

Proves the riskiest assumption first. **If the proof fails, stop and bring the result back before any other task.**

**Files:**
- Create: `internal/core/isolation/remote.go`, `remote_test.go`
- Create: `tests/real/systemd/{Dockerfile,check.sh}`; add a `systemd` target to `tests/real/run.sh`
- Modify: `internal/cli/isolation.go`, `templates/panel/meow-helper.service`

**Interfaces:**
- Produces:
```go
type Accounts interface {
	Provision(ctx context.Context, domain, wantUser string) (Entry, Paths, error)
	Remove(ctx context.Context, domain string) error
}
// Remote satisfies Accounts by running "meow isolation account ..." outside the caller's sandbox.
type Remote struct {
	Runner sys.Runner
	Root   string
	Meow   string // "/usr/local/bin/meow"
}
```
- CLI: hidden `meow isolation account add DOMAIN [--user U]` prints the `Entry` as one JSON line; `account remove DOMAIN` prints nothing. Both use the same `Provisioner` as `site add`.

- [ ] **Step 1: Failing tests** in `remote_test.go` with a recording runner:
  - `Provision(ctx, "a.example.com", "")` runs exactly `systemd-run --wait --pipe --collect --quiet /usr/local/bin/meow isolation account add a.example.com` and returns the decoded `Entry` and `PathsFor` paths.
  - With `wantUser: "shop"`, the argv ends `a.example.com --user shop`.
  - `Provision(ctx, "../x", "")` fails with no command run.
  - A non-zero exit returns an error containing the child's stderr.
- [ ] **Step 2:** `go test ./internal/core/isolation` fails (`Remote` undefined).
- [ ] **Step 3:** Implement `Remote` and the two hidden commands; add `/meow /etc/logrotate.d -/var/lib/meow-lemp/acme` to the unit's `ReadWritePaths`.
- [ ] **Step 4:** Tests pass.
- [ ] **Step 5: Proof under real systemd.** The container boots systemd and runs a transient unit with the helper unit's sandbox lines. Inside it, `check.sh` asserts: plain `useradd` fails; `meow isolation account add proof.test` succeeds through `systemd-run` and the user exists; `account remove` deletes it; a file that user left in the host `/tmp` is gone afterwards (the helper's `PrivateTmp` would have hidden it).

Run: `tests/real/run.sh systemd`  Expected: every line `PASS`.
- [ ] **Step 6:** Commit `feat(helper): create site accounts outside the sandbox`.

### Task 2: Site manager entry points the helper can call

**Files:** Modify `internal/core/stack/site/isolated.go`, `manage.go`; test `isolated_test.go`, `isolated_lifecycle_test.go`

**Interfaces:**
- Consumes: `isolation.Accounts` (Task 1).
- Produces:
```go
// on Manager: Accounts isolation.Accounts // nil = the local Provisioner
func (m *Manager) Prepare(ctx context.Context, domain, wantUser string) (isolation.Entry, isolation.Paths, error)
func (m *Manager) Release(ctx context.Context, domain string) error
func IsolatedPoolFile(poolDir, domain string) string
func IsolatedSock(sockDir, ver, id string) string
func IsolatedPoolConfig(e isolation.Entry, p isolation.Paths, sock string) PoolConfig
func LogrotateConf(p isolation.Paths, user string) string
```
- `Prepare` = provision, starter `conf.d/php.ini` (kept if present), logrotate file, activate. `Release` = today's `removeIsolated`, plus removal of the panel cron file `/etc/cron.d/lemp-<domain with . as _>`; it works with no vhost and returns nil for an unknown domain.

- [ ] **Step 1: Failing tests:** `Prepare` leaves a registry entry in `StateActive`, an empty `public_html`, `/etc/logrotate.d/meow-<domain>` naming the user, and no vhost or pool; a failing logrotate write leaves no entry and no user. `Add` uses `m.Accounts` when set.
- [ ] **Step 2:** Run, expect failure.
- [ ] **Step 3:** Implement by extracting from `addIsolated` / `removeIsolated`; both keep calling the shared code.
- [ ] **Step 4:** `go test ./internal/core/stack/site` passes, existing tests unchanged.
- [ ] **Step 5:** Commit `refactor(site): expose isolated prepare and release`.

### Task 3: Helper creates, serves and removes isolated sites

**Files:**
- Create: `internal/panel/helper/site_account.go`, test beside it
- Modify: `internal/panel/helper/{sites,server,vhosts,tools}.go`, `rpc/{protocol,client}.go`, `internal/core/stack/site/vhost_panel.go`, the panel vhost template
- Delete: `internal/panel/helper/siteuser.go`

**Interfaces:**
- Consumes: Task 2.
- Produces:
```go
type SiteCreateArgs struct { Domain, User string } // json: domain, user,omitempty
type SiteInfo struct { Domain, User, Dir string }  // Dir = /meow/<domain>
type SiteRemoveArgs struct { Domain string }
func (c *Client) CreateSite(ctx context.Context, a SiteCreateArgs) (SiteInfo, error) // action "site.create"
func (c *Client) RemoveSite(ctx context.Context, a SiteRemoveArgs) error             // action "site.remove"
```
- New codes: `CodeIsolationOff` ("run 'sudo meow isolation enable' first"), `CodeSiteFilesExist`, `CodeUserTaken`.
- `PanelVhostData` replaces `LogDir` with `AccessLog`, `ErrorLog`, and gains `Include` (`<conf.d>/nginx/*.conf`).

- [ ] **Step 1: Failing tests:**
  - `site.create` on a disabled server returns `CodeIsolationOff`; with files in `public_html` returns `CodeSiteFilesExist` and writes nothing; after emptying the folder it succeeds.
  - `writePool` writes `meow-<domain>.conf` with `user = s_…`, `listen.group = meow-web`, the panel's PM and max children, `open_basedir` under `/meow/<domain>/`; panel ini values override `conf.d/php.ini` ones, and keys `ParseSiteIni` rejects never appear.
  - `writePool` and `writeVhost` for an unregistered domain return `CodeNotFound`.
  - `writeVhost` root is `/meow/<domain>/public_html/<root>`, logs are under `/meow/<domain>/logs/nginx/`.
  - `site.remove` on a disabled site (no vhost, no pool) removes user, entry, logrotate and `lemp-` cron file; a second call returns nil.
- [ ] **Step 2:** Run, expect failure.
- [ ] **Step 3:** Implement. `writePool` calls `Host.EnsureOPcache` for its version. The helper's `Manager` gets `Accounts: isolation.Remote{...}`, including in tool jobs (`wp_install`, `laravel_new`).
- [ ] **Step 4:** `go test ./internal/panel/... ./internal/core/stack/site` passes.
- [ ] **Step 5:** Commit `feat(helper)!: serve panel sites as their own users`.

### Task 4: Panel server and UI

**Files:** Modify `internal/panel/server/{sites,validators,helper_err,tools}.go`, `openapi.go`; `web/src/routes/sites/+page.svelte`, `sites/[id]/GeneralTab.svelte`; new migration `internal/panel/store/migrations/012_site_user.sql`

**Interfaces:**
- Consumes: `CreateSite`, `RemoveSite` (Task 3).
- Produces: `Site.User string` (`json:"user"`), `Site.Dir string` (`json:"dir"`); `siteReq.User` (`json:"user"`, empty or `^[a-z][a-z0-9_-]{2,31}$`, ignored on update).

- [ ] **Step 1: Failing tests:** creating a site calls `site.create`, then pool, then vhost; a failing vhost write calls `site.remove`; deleting a site ends with `site.remove`, also for a disabled or imported one; `CodeSiteFilesExist` and `CodeUserTaken` become field errors on `domain` and `user`.
- [ ] **Step 2:** Run, expect failure.
- [ ] **Step 3:** Implement. The add dialog gets an optional "System user" input whose placeholder shows the suggested `s_<domain with _>`; the General tab shows user and folder read-only; the delete confirmation says files are kept in `/meow/<domain>/`.
- [ ] **Step 4:** `go test ./internal/panel/server`, then `cd web && pnpm check && pnpm test && pnpm build`. Add a case to `web/test/site-form-error.test.mjs` for the `user` field error.
- [ ] **Step 5:** Commit `feat(web)!: pick a system user when adding a site`.

### Task 5: File manager, backup and restore

**Files:** Modify `internal/panel/helper/{files,backup}.go` and their tests

**Interfaces:**
- Produces: `func (s *Server) openSite(domain string) (*os.Root, isolation.Entry, error)` jailed at `public_html`; `UnknownDomain` → `CodeNotFound`.

- [ ] **Step 1: Failing tests:** write, mkdir, upload and restore all produce owner = entry UID, group = `meow-web` GID, files `0640`, dirs `2750`; a restored archive carrying uid 0 and mode `4755` comes out as the site user without setuid; `fs.read` of `../conf.d/php.ini` is refused; a symlink in `public_html` pointing outside is not followed by read, write or backup.
- [ ] **Step 2:** Run, expect failure.
- [ ] **Step 3:** Implement. The backup archive format does not change; the space check measures `public_html`'s filesystem.
- [ ] **Step 4:** Tests pass.
- [ ] **Step 5:** Commit `fix(helper): keep panel file writes owned by the site`.

### Task 6: Cron, logs and monitoring

**Files:** Modify `internal/panel/helper/{cron,logs,server}.go`, `rpc/cron.go`, `internal/panel/server/{cron,sites}.go`, `internal/panel/monitoring/monitor.go`

**Interfaces:**
- Produces: `func CronCommand(phpBin, codeDir string, e CronEntry) string`. `phpBin` is `/usr/bin/php<X.Y>` (Debian) or `/opt/remi/php<XY>/root/usr/bin/php` (RHEL).
- Log ids stay `site:<domain>:access|error`, plus `site:<domain>:php`.

- [ ] **Step 1: Failing tests:** the cron file's user column is the site user and the command is `<phpBin> /meow/<domain>/public_html/artisan schedule:run`; changing a site's PHP version rewrites its cron file; a static site uses the default PHP; the log catalogue lists the three logs from `/meow/<domain>/logs/`; tailing a `logs/php/error.log` that is a symlink or not a regular file returns an error and no content; disk usage is measured on `isolation.Home`.
- [ ] **Step 2:** Run, expect failure.
- [ ] **Step 3:** Implement; open per-site logs with `O_NOFOLLOW|O_NONBLOCK` and check the file type on the open handle.
- [ ] **Step 4:** Tests pass.
- [ ] **Step 5:** Commit `fix(helper): run site cron and read site logs per user`.

### Task 7: Certificates and import

**Files:** Modify `internal/panel/helper/{certs,vhosts}.go`, `internal/core/stack/site/vhost.go`, `templates/vhost-*.conf`, the panel vhost template, `internal/panel/server/sites.go`

**Interfaces:**
- Produces: `const isolation.ACMERoot = "/var/lib/meow-lemp/acme"` (root, `0755`, SELinux `httpd_sys_content_t`, created by `Host.Enable`). Every vhost contains:
```nginx
location ^~ /.well-known/acme-challenge/ { auth_basic off; root /var/lib/meow-lemp/acme; }
```
- `site.scan` returns only registered sites that have a vhost; `Root` is relative to `public_html`.

- [ ] **Step 1: Failing tests:** certbot is called with `-w /var/lib/meow-lemp/acme`; the rendered CLI and panel vhosts contain the location, with `auth_basic off`; scan lists a CLI-made site (types php, static, wordpress, laravel) and skips an unregistered vhost; importing then saving keeps the same user and pool file.
- [ ] **Step 2:** Run, expect failure.
- [ ] **Step 3:** Implement; delete `docRootOf` and installer-pool dropping.
- [ ] **Step 4:** Tests pass; update vhost goldens.
- [ ] **Step 5:** Extend `tests/real/isolation/check.sh`: a site made with the helper actions cannot read, include or reach the socket of a CLI-made one, and the reverse; a panel upload is served by nginx. Run `tests/real/run.sh isolation`, expect 0 `FAIL`.
- [ ] **Step 6:** Commit `feat(helper)!: use one ACME webroot and import only isolated sites`.

---

# Part 2: The only mode

### Task 8: Install prepares the server

**Files:** Modify `internal/core/stack/{install,install_resume}.go`, `internal/cli/isolation.go`

- [ ] **Step 1: Failing tests:** a full install calls `Host.Enable` after PHP is installed, without prompting; a resumed install that already passed that point calls it again safely; with `fs.protected_hardlinks=0` the install stops with the existing hardlink message; `meow isolation enable` and `disable` are unknown commands, `status` still works.
- [ ] **Step 2:** Run, expect failure.
- [ ] **Step 3:** Implement; delete `Host.Disable`, `RiskyLinks` and their tests (no old sites exist). Error texts that said "run meow isolation enable" now say "run meow install".
- [ ] **Step 4:** Tests pass.
- [ ] **Step 5:** Commit `feat(install)!: prepare every server for isolated sites`.

### Task 9: Delete the old mode

**Files:** Modify `internal/core/stack/site/{manage,site,user,vhost,pool}.go`, `internal/cli/{site,apps,install,runtime,dashboard}.go`, `internal/core/state/{state,env}.go`, `internal/core/stack/{stack,install}.go`, `nginx/nginx.go`, `internal/panel/helper/{server,sites}.go`, `rpc/protocol.go`

- [ ] **Step 1: Failing tests:** `meow site add a.test` with no flags registers an isolated site; `--isolated`, `--root`, `--pma` and `meow site root` are rejected as unknown; `wp install` and `laravel new` isolate; `meow site list` shows the user column from the registry, including disabled panel sites; `env.json` has no `sites_root` and an old one containing it still loads.
- [ ] **Step 2:** Run, expect failure.
- [ ] **Step 3:** Delete: the non-isolated branch of `Add`/`Remove`/`Fix`, `AddOptions.{Isolated,Root,PMA}`, `site_*` user creation and `ExistingUser`, `sites_root` / `MEOW_SITES_ROOT`, `SessionDir`, `ToolRunArgs.PMA`, `VhostArgs.Adopt` handling for installer pools, and `PanelPoolSpec`. Rename `addIsolated` and friends to `add`, `remove`, `fix`.
- [ ] **Step 4:** Tests pass. `grep -rnE 'sites_root|SitesRoot|/var/www|site_[a-z]+_com' --include='*.go' --include='*.conf' internal templates` prints nothing.
- [ ] **Step 5:** Update `GLOSSARY.md` (create if missing: site, site user, registry), `docs/INIT-CONTRACT.md`, `docs/GO-MIGRATION.md`, `docs/VM-TEST.md`, `tests/parity` and `tests/smoke.sh`. Run `sh tests/smoke.sh` and the parity tests.
- [ ] **Step 6:** Commit `feat(cli)!: make isolation the only site mode` with a `BREAKING CHANGE:` body saying servers must be reinstalled.

---

# Part 3: phpMyAdmin on its own domain

### Task 10: Dedicated vhost, user and pool

**Files:** Modify `internal/core/stack/pma/pma.go`, `internal/cli` (pma command), `extras.go`; create `templates/pma-vhost.conf`, `templates/pool-pma.conf`; delete `templates/pma.conf`

**Interfaces:**
- Produces: `func (m *Manager) Install(ctx context.Context, domain string) error`; state key `pma_domain`.
- System user `meow-pma` (no shell); pool file `meow_pma.conf` (an underscore can never be a domain); `config.inc.php` `root:meow-pma 0640`; `/var/lib/phpmyadmin` and its sessions owned by `meow-pma`, `0700`.

- [ ] **Step 1: Failing tests:** `meow pma install` without `--domain` asks when interactive and errors otherwise; a domain that already has a vhost or registry entry is refused with nothing changed; the vhost keeps basic auth and the denied paths of the old snippet and passes the ACME location without auth; running install again with another domain moves it; `pma remove` deletes vhost, pool and user; `pma attach` is unknown.
- [ ] **Step 2:** Run, expect failure.
- [ ] **Step 3:** Implement. The summary prints the URL and `meow ssl enable <domain>`, because the login travels in clear text until then.
- [ ] **Step 4:** Tests pass. Add to `tests/real/isolation/check.sh`: a site user cannot read `config.inc.php` or the phpMyAdmin sessions, or connect to its socket; `meow ssl enable` accepts the domain's vhost.
- [ ] **Step 5:** Commit `feat(cli)!: serve phpMyAdmin from its own domain`.

### Task 11: phpMyAdmin in panel Tools

**Files:** Modify `internal/panel/server/tools.go`, `internal/panel/helper/tools.go`, `rpc/protocol.go`, `templates/panel/meow-helper.service`, `web/src/routes/tools/+page.svelte`

- [ ] **Step 1: Failing tests:** `pma_install` requires a valid domain and passes it through; `pma_attach` is gone from the tool list; creating `meow-pma` goes through `systemd-run` like site accounts (reuse the hidden command: `meow isolation account pma add|remove`).
- [ ] **Step 2:** Run, expect failure.
- [ ] **Step 3:** Implement; drop the phpMyAdmin checkbox from the app-install forms.
- [ ] **Step 4:** `go test ./internal/panel/...`; `cd web && pnpm check && pnpm test && pnpm build`.
- [ ] **Step 5:** Commit `feat(web)!: install phpMyAdmin on its own domain`.

---

## Before merging

- [ ] `tests/real/run.sh isolation` and `tests/real/run.sh systemd`: 0 `FAIL`.
- [ ] CI green on the branch.
- [ ] On VMs (Ubuntu, and Rocky with SELinux enforcing), run `docs/VM-TEST.md`: install, add from CLI and panel, upload, cron, certificate issue, remove, phpMyAdmin, reboot. **Containers do not prove SELinux.** If no VM is available, say so when reporting.
