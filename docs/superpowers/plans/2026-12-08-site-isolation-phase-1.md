# Site Isolation Phase 1 (core and CLI) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task.

**Goal:** `meow site add --isolated [--user X]` creates a site with its own user, PHP-FPM pool and `/meow/<domain>/` tree that other sites cannot read.

**Architecture:** a new package `internal/core/isolation` owns the registry, names, paths, per-site provisioning and the one-time host setup. `core/stack/site` calls it for isolated sites and is unchanged for the rest.

**Tech Stack:** Go, nginx.org nginx, PHP-FPM, Docker for the real check.

**Spec:** docs/superpowers/specs/2026-12-08-site-isolation-design.md

## Global Constraints

- Opt-in: without `--isolated`, generated files and output are byte-identical to today (goldens, `tests/parity` unchanged).
- Paths are computed from the domain, never accepted from input. All host paths are prefixed with `state.Store.Root` so tests run in a temp dir.
- Commands go through `sys.Runner` so tests use `sys.NewFake()`; tests never need root and must pass on macOS. `GOOS=linux go build ./...` must pass.
- nginx workers run as `meow-web`, also in group `nginx`. No PHP pool ever runs as `meow-web`.
- Layout (owner:group mode):
  - `/meow`, `/meow/<d>`, `/meow/<d>/logs` root:root 0711
  - `public_html` user:meow-web 2750, files 0640
  - `conf.d`, `conf.d/nginx` root:user 0750; `conf.d/php.ini` 0640
  - `logs/nginx` root:meow-web 0750
  - `logs/php` user:user 0750
  - `tmp` user:meow-web 2700
  - `sessions` user:user 0700
  - FPM socket user:meow-web 0660
- Registry `/etc/meow-lemp/sites.json`, root 0600, `version: 1`, flock, atomic writes (`sys.WriteFile`).
- Default user `s_<domain, non-alphanumerics to _>`; if over 32 or taken, `s_<first 23 of slug>_<6 hex sha256(domain)>`. User-chosen names match `^[a-z][a-z0-9_-]{2,31}$` and are not `root`, `nginx`, `mysql`, `www-data`, nor start with `meow` or `systemd`.
- Pool file `meow-<domain>.conf`, section `[meow-<domain>]`, socket `<sock_dir>/meow-<id>-<XY>.sock` (id = 8 random hex, XY = version without dot).
- Conventional Commits, one commit per task. Never push.
- Follow existing code style; plain comments that say why.

## Review Focus

- A run that fails half way (useradd ok, pool test fails): no user, registry entry or vhost is left, and a retry works.
- `--isolated` on a host where nginx.conf was reverted to `user nginx;` by a package upgrade: refused with the command to run.
- `--user` naming an existing system account: refused, account untouched.
- Removing an isolated site whose account's UID no longer matches the registry: the account is not deleted.
- A symlink planted by the site inside `public_html` before `meow site fix`: root must not change the owner or mode of its target.

---

### Task 1: registry, names and paths

**Files:** Create `internal/core/isolation/{registry,names,paths}.go` and `_test.go` files.

**Interfaces (produces):**
```go
const WebUser = "meow-web"
type Entry struct { Domain, ID, User string; UID, GID int; State string } // json: domain,id,user,uid,gid,state
const StateProvisioning, StateActive = "provisioning", "active"
type Registry struct{ Path string }
func RegistryAt(root string) Registry                  // <root>/etc/meow-lemp/sites.json
func (r Registry) Get(domain string) (Entry, bool, error)
func (r Registry) List() ([]Entry, error)              // sorted by domain
func (r Registry) Put(e Entry) error                   // insert or replace; refuses a User held by another domain
func (r Registry) Delete(domain string) error
func DefaultUser(domain string) string
func HashedUser(domain string) string
func ValidUser(name string) bool
func NewID() (string, error)
type Paths struct { Base, Code, Conf, NginxConf, PHPIni, Logs, NginxLogs, PHPLogs, Tmp, Sessions string }
func Home(root string) string                          // <root>/meow
func PathsFor(root, domain string) (Paths, error)      // error unless domain is a plain host name (no '/', no "..", not empty)
```

- [ ] Tests: `DefaultUser("a.example.com") == "s_a_example_com"`; a 40-char domain yields a 32-char name equal to `HashedUser`; `HashedUser("a-b.com") != HashedUser("a.b.com")`; `ValidUser` accepts `shop`, rejects `ab`, `Root`, `root`, `meow-x`, `systemd-x`, `1abc`; `PathsFor(root,"../x")` errors; `Code` is `<root>/meow/<d>/public_html`, `PHPIni` is `conf.d/php.ini`, `NginxConf` is `conf.d/nginx`.
- [ ] Tests: Put/Get/List/Delete round trip; file mode 0600 and contains `"version": 1`; missing file means empty; unknown version errors; 20 concurrent `Put`s of different domains all survive.
- [ ] Implement, run `go test ./internal/core/isolation/`, commit `feat(site): add the isolated-site registry`.

### Task 2: provision and remove one site

**Files:** Create `internal/core/isolation/provision.go`, `provision_test.go`.

**Interfaces:**
- Consumes: Task 1; `sys.EnsureSystemUser`, `sys.RemoveSystemUser`, `sys.Chown`, `sys.ChownR`.
- Produces:
```go
type Labeler interface { SELinuxPath(ctx context.Context, dir, typ string) error }
type Provisioner struct {
	Runner sys.Runner
	Root   string
	Labels Labeler                                 // may be nil
	Lookup func(name string) (uid, gid int, err error) // nil = os/user
}
func (p Provisioner) Provision(ctx context.Context, domain, wantUser string) (Entry, Paths, error) // state "provisioning"
func (p Provisioner) Activate(domain string) error
func (p Provisioner) Repair(ctx context.Context, domain string) error  // re-apply layout owners and modes
func (p Provisioner) Remove(ctx context.Context, domain string) error  // keeps files
```

Behaviour: `Provision` fails if the domain is already registered as active, or `/meow/<d>/public_html` exists and is not empty. A chosen or default name is "taken" when `id <name>` or `getent group <name>` succeeds or the registry holds it; a taken default falls back to `HashedUser`, a taken chosen name is an error. User is created with home `Paths.Base`. Any failure after useradd undoes the user and the registry entry. SELinux labels: `Code`, `Tmp`, `Sessions`, `PHPLogs` with `""`; `NginxLogs` `httpd_log_t`; `Conf` `httpd_config_t`.

`Repair` must never follow symlinks inside `Code`: use `chown -R -h`-safe forms (`chown -R` does not follow by default; modes via `find <Code> -type d -exec chmod 2750 {} +` and `-type f ... 0640`, which skip symlinks). Writable-by-site directories are never chmod-ed with a plain recursive `chmod`.

`Remove`: `chown -R root:root` the base, `chmod 0700` public_html, delete the account only if its current UID equals the registry's, then delete the entry.

- [ ] Tests with `sys.NewFake()` (make `id`/`getent` fail to mean "free"): directories exist; the exact `chown`/`chmod` command lines match the layout table; chosen name taken errors with no `useradd`; default taken uses the hashed name; a failing `chown` leaves no registry entry and runs `userdel`; `Remove` with a mismatched UID runs no `userdel`.
- [ ] Implement, test, commit `feat(site): provision an isolated user and folder tree`.

### Task 3: one-time host setup

**Files:** Create `internal/core/isolation/host.go`, `host_test.go`, `internal/cli/isolation.go`; register it in `internal/cli/cli.go`.

**Interfaces:**
```go
type Host struct {
	Runner sys.Runner
	Root   string
	Layout nginx.Layout
	Txn    *txn.Txn
	PHP    []state.PHP     // Ver, IniDir
	PHPService func(ver string) string
	SitesRoot string
}
func (h Host) Enabled() bool              // nginx.conf says "user meow-web;" and the drop-in exists
func (h Host) Enable(ctx context.Context) error   // idempotent
func (h Host) Disable(ctx context.Context) error  // refuses while the registry has entries
func (h Host) RiskyLinks() ([]string, error)      // symlinks under SitesRoot whose owner differs from their target's
```
CLI: `meow isolation status|enable|disable`. `enable` lists risky links and asks `AskYN("ISOLATION", ...)`, default no when there are any, yes otherwise.

`Enable`: `sys.EnsureSystemUser(meow-web)`; `usermod -aG nginx meow-web`; create `/meow` 0711; in one transaction rewrite the main-context `user` directive of nginx.conf to `user meow-web;` and write `conf.d/00-meow-isolation.conf` containing `disable_symlinks if_not_owner;`, commit target `nginx`; write `<IniDir>/99-meow-isolation.ini` (`opcache.validate_permission=1`, `opcache.validate_root=1`) per PHP version and restart each PHP-FPM service. `Disable` restores `user nginx;` and removes both drop-ins.

- [ ] Tests: enable on a fixture nginx.conf (`user  nginx;`) rewrites only that line; running twice changes nothing; a failing `nginx -t` restores both files; disable round-trips to the original bytes; disable with a registry entry errors; `RiskyLinks` reports nothing for a link to a same-owner file.
- [ ] Implement, `go test ./...`, commit `feat(site): add meow isolation to prepare the host`.

### Task 4: `meow site add --isolated`

**Files:** Create `internal/core/stack/site/isolated.go`, `isolated_test.go`; modify `manage.go`, `pool.go`, `templates/vhost-{php,static,wordpress,laravel}.conf`, `internal/cli/site.go`.

**Interfaces:**
- Consumes: Tasks 1-3.
- Produces: `AddOptions.Isolated bool`, `AddOptions.User string`; `Site.User string` (empty for ordinary sites); `Manager.Lookup func(name string)(int,int,error)` passed to the provisioner; `PoolConfig` gains `ListenGroup`, `OpenBasedir`, `TmpDir`, `ErrorLog`, `AdminIni []IniPair` (use the existing ini pair type), all optional so existing output is unchanged; `func ParseSiteIni(b []byte) (pairs []IniPair, ignored []string)` in `isolated.go` (`IniPair` meaning the existing ini pair type).

Behaviour: `--user` needs `--isolated`; `--isolated` rejects `--root`; requires `Host.Enabled()`, else error "Run 'sudo meow isolation enable' first.". `Site.Base` = `Paths.Code`; doc root is `Code` (`Code/public` for laravel). Provision happens **before** `AppHook`; after files exist call `Repair`; on any later error call `Remove` and delete a vhost/pool written. `Activate` last. Templates take `@ACCESSLOG@`, `@ERRORLOG@`, `@CUSTOM@`; for isolated sites logs are `logs/nginx/{access,error}.log` and `@CUSTOM@` is `include <NginxConf>/*.conf;`, for others exactly today's text. Pool: `pm = ondemand`, `max_children 5`, `open_basedir` = Base/public_html, tmp, sessions only (no `/tmp`); `session.save_path`, `upload_tmp_dir`, `sys_temp_dir`, `soap.wsdl_cache_dir`, `error_log` inside the tree; `session.gc_probability = 1`. `conf.d/php.ini` is parsed against the allowlist `memory_limit, upload_max_filesize, post_max_size, max_execution_time, max_input_time, max_input_vars, display_errors, date.timezone`, values matching `^[A-Za-z0-9_/+.-]{1,64}$`, rendered as `php_admin_value`; the raw file is never included. A starter `conf.d/php.ini` holding only comments is written.

- [ ] Tests: vhost has the tree's root, logs, socket and include; pool has the names, `listen.group = meow-web`, no `/tmp/`; static site gets no pool; not enabled / `--root` / `--user` without isolated are errors; a failing `php-fpm -t` leaves no vhost, pool or registry entry; `ParseSiteIni` drops `open_basedir=/` and a value containing a newline or `;`; existing tests and goldens unchanged.
- [ ] Implement, `go test ./...`, commit `feat(site): create isolated sites with --isolated`.

### Task 5: remove, fix, list, log rotation

**Files:** Modify `internal/core/stack/site/{manage,isolated,user}.go`, `internal/cli/site.go`, `internal/core/isolation/{provision,host}.go`; tests alongside.

Behaviour for domains in the registry:
- `Remove` deletes `meow-<d>.conf` pools of every version, the vhost, `/etc/logrotate.d/meow-<d>`, the scheduler cron `/etc/cron.d/meow-lemp-<d with dots as dashes>`, then `Provisioner.Remove`.
- `Fix` calls `Repair` and re-renders the pool (picking up `conf.d/php.ini`) in a transaction; it never runs `FixPermissions` on an isolated tree.
- `List` adds `Entry.User`; the CLI prints a `USER` column only when at least one site is isolated.
- `Add` writes `/etc/logrotate.d/meow-<d>`: both log dirs daily, rotate 14, compress, delaycompress, missingok, notifempty; the PHP block has `su <user> <user>`; the nginx block runs `kill -USR1` on `/run/nginx.pid` in `postrotate`.
- `Host.Enable` writes `/etc/fail2ban/jail.d/meow-isolation.local` when `/etc/fail2ban` exists, extending `logpath` of `nginx-http-auth` and `nginx-botsearch` with `/meow/*/logs/nginx/error.log` (keep `/var/log/nginx/*error.log`); `Disable` removes it. `Add` runs `fail2ban-client reload` when that file exists, ignoring failure.

- [ ] Tests for each bullet, including that ordinary sites behave as before.
- [ ] Implement, `go test ./...`, commit `feat(site): remove, fix and rotate isolated sites`.

### Task 6: install apps as the site user

**Files:** Modify `internal/core/sys/sys.go`, `internal/panel/helper/exec.go`, `internal/core/stack/{wp,composer,laravel}/*.go`; tests alongside.

**Interfaces:** `sys.Cmd.User string`: `Exec` runs the command with that account's uid, gid and only its primary group, and when `Env` is nil sets `PATH`, `HOME`, `USER`. `Cmd.String()` is unchanged. Any other `Runner` implementation that starts processes must return an error for a non-empty `User` rather than run as root.

Behaviour when `Site.User != ""`:
- WordPress: unpack with `tar` as the user, archive on `Stdin` (`-xzf -`), `Dir` the doc root; `wp-config.php` is chowned to the user before `core install`; wp-cli runs as the user with `--prompt=admin_password` and the password on `Stdin`, never in `Args`, without `--allow-root`.
- Composer `create-project` runs as the user with `HOME` and `COMPOSER_HOME` under `<base>/tmp`, no `COMPOSER_ALLOW_SUPERUSER`.
- `.env` is handed back to the user after editing; the scheduler cron line names the site user.
- Ordinary sites: identical commands to today.
- CLI: `meow wp install` and `meow laravel new` (`internal/cli/apps.go`) gain `--isolated` and `--user`, passed through `AddOptions`.

- [ ] Tests assert `Calls()[i].User`, that no `Args` element contains the admin password, the cron line, and that ordinary-site tests are unchanged. `Exec` with an unknown `User` errors without running.
- [ ] Implement, `go test ./...`, commit `feat(site): install WordPress and Laravel as the site user`.

### Task 7: real isolation check in a container

**Files:** Modify `tests/real/run.sh` (new `isolation` target, not in the default set), create `tests/real/isolation/{Dockerfile,check.sh,systemctl}`, add a short section to `docs/VM-TEST.md`.

Image: `$NGINX_IMAGE` plus Debian `php-fpm php-cli curl`; `systemctl` is a shim that starts/reloads nginx and php-fpm directly; `check.sh` writes the minimal `/etc/lemp/env.json` meow needs, then with a cross-compiled `meow` runs: `isolation enable`, `site add --isolated a.test`, `site add --isolated b.test`, `site add legacy.test`.

Assertions (`check.sh` prints PASS/FAIL per line and exits non-zero on any FAIL), probing from a PHP script served by site a:
cannot read b's code, `conf.d`, logs, sessions; cannot connect to b's socket; cannot `include` b's already-cached PHP file; an HTTP request for a symlink in a pointing at b's file returns 403; as user `nginx`, cannot read a's code. Must work: static file and PHP of a, b and legacy over HTTP; a session round trip; an uploaded file moved into `public_html` is served; `meow site remove a.test` removes the account.

A failing assertion means the design or code is wrong: report it, do not weaken the assertion.

- [ ] Write the check, run `tests/real/run.sh isolation`, expected all PASS.
- [ ] Commit `test(site): check isolation against real nginx and PHP-FPM`.
