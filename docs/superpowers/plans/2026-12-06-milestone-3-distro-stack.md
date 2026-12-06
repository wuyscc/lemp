# Milestone 3: Distro and Stack Base Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Port the OS/distro layer, version discovery, fresh-server check, tuning, and the nginx / MariaDB / MySQL / PHP-FPM base installers (with `db`, `phpini`, `phpcfg`) from bash to Go under `internal/core/`, behind the interfaces milestone 2 defined (`sys.Runner`, `ui.UI`, `txn.Host`, `state`, `secrets`).

**Architecture:** Every package returns errors (no `die`/`exit`), takes collaborators as arguments (`sys.Runner`, `*ui.UI`, a root-dir prefix for tests, injected clock/HTTP/env), and is tested with `sys.Fake` and `t.TempDir()`; nothing reads `os.Getenv`, the clock or the network directly. The two distro families implement one `distro.Distro` interface. Nothing is wired into cobra yet (milestone 5); commands call these packages later.

**Tech Stack:** Go 1.27.4 standard library only (new in this milestone: `embed`, `net/http`, `net/http/httptest` in tests). Oracle (read-only): `init/lib/*.sh`, `init/distro/*.sh`, `init/modules/*.sh`, `init/tests/*_test.sh`, `init/versions.fallback`.

**Spec:** `docs/GO-MIGRATION.md` (sections: Milestones 3, Contract, Verification).

## Global Constraints

- Module `meow`; packages: `internal/core/{osinfo,svc,prompt,distro,versions,fresh,tune}` and `internal/core/stack/{nginx,db,php}`. `internal/core/...` must not import cobra, any `internal/{api,auth,helper,server,store,sysinfo,totp,certtest}`, or fiber/sqlite/age/minio/sftp (`make depguard` enforces it; keep it green).
- Standard library only. No new `go.mod` requirements.
- No `os.Getenv`, `time.Now`, `os.Stdin`, or `http.DefaultClient` inside `internal/core`: take `Getenv func(string) string`, `Now func() time.Time`, `io.Reader`, and an `HTTPDoer` interface (`Do(*http.Request) (*http.Response, error)`) as arguments. Tests inject fakes.
- Filesystem paths that tests redirect take a `Root string` field (prefix; "" = real `/`), replacing bash `MEOW_TEST_ROOT` / `MEOW_NGINX_DIR`.
- Behaviour matches the bash oracle command for command: the exact argv sequences recorded by `sys.Fake` are asserted in tests (package names, flags, descriptions as in bash `run "desc" ...`). Output strings produced via `ui` match the bash text.
- Secrets (DB passwords, SQL with passwords) are never in argv or logs: SQL goes over `Cmd.Stdin`; generated passwords are saved with `secrets.Store` and printed once by the caller.
- Real network and real package managers are never touched by tests. `go vet ./...`, `staticcheck ./internal/core/...` and `go test ./... -count=1` stay green after every task.
- One commit per task, message as given; trailer `Co-Authored-By: Claude Sonnet 5.5 <noreply@anthropic.com>`. Do not touch `init/` or `panel/`.

## Rulings made while planning

- `distro.MySQLRoot` returns the generated password instead of saving credentials itself (`distro` stays free of credential storage); `distro.Options` gains `Rand io.Reader`; the MySQL installer in `stack/db` (Task 8) saves a non-empty result as `mysql_root_password` and prints it once. Passwords never go in argv (bash put them in `-p...`; the Go port improves on that). Decided after the Task 3 review.

- `phpcfg`'s upgrade of pre-snippet vhosts (`phpcfg_old_vhosts`, `phpcfg_upgrade*`, which call `vhost_list`, `vhost_get`, `vhost_include_has`) depends on the vhost module and is milestone 4. Milestone 3 ports `phpcfg` show/set/validate and the nginx snippet writer only; milestone 4 adds the upgrade. (Cost if wrong: one function moves milestones.)
- `distro` exposes repo probe **URLs**, not probe results: HTTP lives only in `versions`, so `distro` stays free of the network.
- Env presets (`MEOW_<VAR>`) reach `prompt`/`versions` as a `Getenv` func supplied by the caller; the cobra layer will build it in milestone 5.

## Review Focus

- A failing vendor repo step (key download, repo file write) must return an error naming the step and leave no half-written repo file (write via temp + rename).
- `versions`: a transient network error must not be cached as "repo missing"; no verified repo for this distro is an error, not a silent fallback; EOL databases are refused even with `MEOW_ALLOW_EOL`.
- `db`: SQL and passwords never appear in `Fake.Lines()`; provisioning is idempotent (re-run keeps working, re-sets the password); database and user names are sanitised to `[A-Za-z0-9_]`, max 32.
- `tune`: results are clamped for tiny (256 MB, 1 CPU) and huge (512 GB, 256 CPU) hosts with no division by zero or negative numbers; the server must really have read the new DB config (buffer pool check within 10%), else roll back.
- `php`: pool user/group edits are idempotent (second run changes nothing) and a `.orig` backup is made exactly once.
- `fresh`: refuses on any leftover (package, service, port 80/443 listener, non-default site content, existing state file), listing every reason, and passes on a clean root.

---

### Task 1: `osinfo` and `svc`

**Files:**
- Create: `internal/core/osinfo/osinfo.go`, `internal/core/osinfo/osinfo_test.go`, `internal/core/svc/svc.go`, `internal/core/svc/svc_test.go`
- Ports: `init/lib/os.sh`, `init/lib/pkg.sh` (service helpers only)

**Interfaces:**
- Produces:
```go
// package osinfo
type Info struct { ID, Version, Codename, Family, Arch string; Major int } // Family "debian"|"rhel"
func Detect(root string, r sys.Runner) (Info, error) // reads root+/etc/os-release; Arch from `uname -m` via r; errors: unreadable file, unsupported OS (message lists supported), version too old ("Ubuntu 22.04+ required.", Debian 11+, EL 8+), no systemd (`systemctl --version` fails)
func Parse(osRelease string) (Info, error)           // pure; the table-driven part
// package svc
type Manager struct { UI *ui.UI; Runner sys.Runner }
func (m Manager) Enable(ctx context.Context, unit string) error  // ui.Run "Enabling and starting <unit>": systemctl enable --now <unit>
func (m Manager) Restart(ctx context.Context, unit string) error // "Restarting <unit>": systemctl restart
func (m Manager) Reload(ctx context.Context, unit string) error  // "Reloading <unit>": systemctl reload
func (m Manager) Active(ctx context.Context, unit string) bool   // systemctl is-active --quiet
func (m Manager) Enabled(ctx context.Context, unit string) bool  // systemctl is-enabled --quiet
```
- [ ] **Step 1: Write failing tests:** `Parse` table (ubuntu 22.04/24.04 ok → debian family; debian 11/12 ok; debian 10 and ubuntu 20.04 rejected with the bash message; rocky/almalinux/rhel/centos 8/9 → rhel; EL 7 rejected; `fedora` unsupported with the "Supported OS" message; missing VERSION_ID; quoted values `ID="rocky"`); `Detect` with a temp root and `Fake` (`uname -m` returns `aarch64`; `systemctl --version` failing gives the "systemd is required." error; missing file errors); `svc` tests assert `Fake.Lines()` exactly and that each ui description is printed; `Active/Enabled` map exit codes.
- [ ] **Step 2:** `go test ./internal/core/osinfo/ ./internal/core/svc/` expect compile failure.
- [ ] **Step 3:** Implement per Interfaces. `Parse` handles `KEY=value` and `KEY="value"`; Major is the integer before the first `.`.
- [ ] **Step 4:** Run the tests, `go vet`, `staticcheck` on both packages; expect PASS.
- [ ] **Step 5: Commit** `feat: osinfo and svc packages`.

### Task 2: `prompt`

**Files:** Create `internal/core/prompt/prompt.go`, `internal/core/prompt/prompt_test.go`. Ports `init/lib/prompt.sh` (no bash test exists; write the tests).

**Interfaces:**
- Consumes: `ui.UI` (styling/printing: use an exported way to print the same `  ? Q value` lines; add the smallest ui accessor if missing and say so).
- Produces:
```go
type Prompter struct {
    UI      *ui.UI
    In      io.Reader            // the terminal, or stdin; nil => any interactive read returns ErrNoInput
    Getenv  func(string) string  // presets MEOW_<VAR>; MEOW_YES
}
var ErrNoInput = errors.New("no input available; set MEOW_* variables for unattended use")
func (p *Prompter) Ask(name, question, def string) (string, error)             // preset MEOW_<NAME> wins and is echoed as "  ? question value"; MEOW_YES=1 returns def without reading; else reads a line, empty => def
func (p *Prompter) AskYN(name, question string, defYes bool) (bool, error)     // answer starts with Y/y => true; hint "[Y/n]" or "[y/N]"
func (p *Prompter) Choose(name, question, def string, opts []Option) (string, error) // Option{Value, Label}; numbered menu, default number marked; invalid input warns "Enter a number from 1 to N." and re-asks; preset value returned as-is (validation is the caller's job)
```
- [ ] **Step 1: Write failing tests** with a `strings.Reader` as `In` and a ui writing to a buffer: preset beats input and is echoed; `MEOW_YES=1` returns defaults for all three without consuming input; empty line gives default; `Choose` default number, valid pick `2`, invalid `x` then `0` then `3` loops with two warnings, out-of-range; EOF mid-menu returns `ErrNoInput`; `AskYN` `n`, `Yes`, empty with each default; menu text matches bash (`    1) label`, question in bold, `  > Choose [n]:`).
- [ ] **Step 2-4:** compile failure; implement; run tests, vet, staticcheck.
- [ ] **Step 5: Commit** `feat: prompt package (port of lib/prompt.sh)`.

### Task 3: `distro` interface, Debian/Ubuntu family, and the `txn.Host` adapter

**Files:** Create `internal/core/distro/distro.go` (interface + constructor + shared helpers), `internal/core/distro/debian.go`, `internal/core/distro/debian_test.go`, `internal/core/distro/host.go`, `internal/core/distro/host_test.go`. Ports `init/distro/debian.sh` (read it, and `init/distro/rhel.sh` for the shared contract).

**Interfaces:**
- Consumes: `osinfo.Info`, `sys.Runner`, `ui.UI`, `svc.Manager`.
- Produces:
```go
type Distro interface {
    Info() osinfo.Info
    // packages
    PkgInstall(ctx context.Context, desc string, pkgs ...string) error
    PkgRefresh(ctx context.Context) error                // warn-only on failure for Debian (bash parity); error on EL
    PkgExists(ctx context.Context, pkg string) bool
    PkgInstalled(ctx context.Context, pattern string) bool
    Base(ctx context.Context) error
    // nginx
    NginxRepo(ctx context.Context) error
    NginxFixLabels(ctx context.Context) error
    // php (versions are "8.3")
    PHPRepo(ctx context.Context) error
    PHPInstall(ctx context.Context, ver string) error
    PHPPost(ctx context.Context, ver string) error
    PHPFPMService(ver string) string; PHPFPMBin(ver string) string; PHPPoolFile(ver string) string
    PHPIniDir(ver string) string; PHPSock(ver string) string; PHPCLI(ver string) string
    // databases
    MariaDBRepo(ctx context.Context, ver string) error; MariaDBInstall(ctx context.Context) error
    MySQLRepo(ctx context.Context, ver string) error; MySQLInstall(ctx context.Context) error
    MySQLService() string
    MySQLRoot(ctx context.Context) (newPassword string, err error) // EL: replaces the expired temporary root password and returns the generated one (the caller saves it with secrets.Store as `mysql_root_password`); Debian returns ""
    DBConfFile(engine string) string; DBConfInclude(ctx context.Context, cnf string) error
    // system
    SELinux(ctx context.Context, sitesRoot string) error
    SELinuxPath(ctx context.Context, dir, typ string) error // typ "" = httpd_sys_rw_content_t
    SELinuxProxy(ctx context.Context) error
    FirewallOpen(ctx context.Context) error
    CertbotInstall(ctx context.Context) error; CertbotTimer() string
    // repo probing: URLs only, HTTP lives in package versions
    RepoProbeURL(product, version string) string          // mariadb|mysql|php; php returns "" on Debian (see PHPIndexURL)
    PHPIndexURL() string                                  // Debian family: the Packages.gz index of Sury/ondrej; EL: ""
}
type Options struct { Info osinfo.Info; Root string; Runner sys.Runner; UI *ui.UI; Svc svc.Manager; Rand io.Reader /* nil = crypto/rand; password generation */ }
func New(o Options) (Distro, error)                       // by Info.Family
type Host struct { D Distro; S svc.Manager }              // implements txn.Host: NginxFixLabels, PHPFPMBin, PHPFPMService from D; Reload/Restart from S
```
  `Root` prefixes every file written by the Go code (apt sources, keyrings, preferences); command paths (`/usr/sbin/php-fpm8.3`) are returned unprefixed.

- [ ] **Step 1: Write failing tests** with `sys.Fake` and a temp `Root`: for Debian assert the exact `Fake.Lines()` and files for `PkgInstall` (`env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq …`), `PkgRefresh` (a failing `apt-get update` warns and returns nil), `PkgExists` (via `apt-cache policy` output with `Candidate: (none)` => false), `PkgInstalled` (dpkg-query `ii`), `Base`, `NginxRepo` (keyring written, `nginx.list` contents for ubuntu vs debian, pin file `99nginx` bytes), `PHPRepo` for ubuntu (software-properties-common + add-apt-repository) and debian (Sury key, list file), `PHPInstall` (package list; `opcache` skipped when `PkgExists` says no, e.g. PHP 8.5), path helpers for 8.3, MariaDB/MySQL repo files and package names, `DBConfFile` per engine, `FirewallOpen` only when ufw is active, certbot, `RepoProbeURL` strings for both vendors, `PHPIndexURL` for ubuntu vs debian, no-op `SELinux*`. A failing `curl` returns an error naming the step and leaves no repo file. `host_test.go`: `Host` satisfies `txn.Host` (compile-time assertion) and forwards correctly.
- [ ] **Step 2-4:** compile failure; implement (write files via temp + rename; use `ui.Run` for every command bash wrapped in `run`, direct `Runner` for the ones bash ran bare, e.g. `gpg --dearmor` with the key on stdin); run tests, vet, staticcheck.
- [ ] **Step 5: Commit** `feat: distro interface and Debian family`.

### Task 4: `distro` RHEL family (Rocky/Alma/RHEL/CentOS)

**Files:** Create `internal/core/distro/rhel.go`, `internal/core/distro/rhel_test.go`, `internal/core/distro/contract_test.go`. Ports `init/distro/rhel.sh` and `init/tests/distro_test.sh`.

**Interfaces:** implements the `Distro` interface from Task 3 (read `internal/core/distro/distro.go` first); `New` returns it for `Family == "rhel"`.

- [ ] **Step 1: Write failing tests** (Fake + temp Root): `contract_test.go` asserts both families satisfy `Distro` (compile-time) and that the exported method sets are identical (reflect over `reflect.TypeOf((*Distro)(nil)).Elem()` vs each concrete type), mirroring the bash "same contract" test; EL package commands (`dnf -q install -y …` as bash, `rpm -qa` pattern, `dnf -q info`) with the stubs from `distro_test.sh` (`rpm -qa mariadb-server` prints a package; nginx exists, `nope` does not); path helpers (`php83-php-fpm`, `/opt/remi/php83/root/usr/sbin/php-fpm`, `/etc/opt/remi/php83/php-fpm.d/www.conf`, ini dir `/etc/opt/remi/php83/php.d`, sock `/var/opt/remi/php83/run/php-fpm/www.sock`, cli); `PHPPost` chown/chmod of session, wsdlcache, opcache dirs only when they exist; SELinux behaviours (disabled => "SELinux is disabled; nothing to configure" and no commands; enforcing => policycoreutils install, setsebool, semanage/restorecon command, exact strings); `SELinuxProxy` skipped when disabled; `NginxFixLabels` restorecon only if the pid file exists; `FirewallOpen` only when firewalld is active; EL8 disables the mariadb/mysql dnf modules before repo use (OS major 8 vs 9); `MySQLRoot` (reads the temporary password from `/var/log/mysqld.log` under Root, errors "Could not find the temporary MySQL root password in /var/log/mysqld.log." when absent; sets the new password WITHOUT putting either password in argv or `Fake.Lines()`: pass the temporary password through a 0600 `--defaults-extra-file` temp file removed afterwards and the `ALTER USER` statement over `Cmd.Stdin`; writes `/root/.my.cnf` under Root atomically with mode 0600 and the bash bytes `[client]\nuser=root\npassword="<new>"\n`; returns the new password built as 24 random `[A-Za-z0-9]` chars (from `Options.Rand`) plus the suffix `aZ1!`; assert no password in any recorded argv); `DBConfInclude` appends `!includedir /etc/my.cnf.d` to `/etc/my.cnf` (under Root) exactly once (second call no change); certbot installs EPEL first; `RepoProbeURL` for mariadb, mysql and php per EL major and arch, `PHPIndexURL` "" .
- [ ] **Step 2-4:** compile failure; implement; tests, vet, staticcheck.
- [ ] **Step 5: Commit** `feat: distro RHEL family`.

### Task 5: `versions`

**Files:** Create `internal/core/versions/versions.go`, `internal/core/versions/probe.go`, `internal/core/versions/fallback.go`, `internal/core/versions/versions.fallback` (copy of `init/versions.fallback`), `internal/core/versions/versions_test.go`. Ports `init/lib/versions.sh`, `init/tests/versions_test.sh` (fixtures in `testdata/fixtures/`, already in the repo).

**Interfaces:**
- Consumes: `distro.Distro` (`RepoProbeURL`, `PHPIndexURL`), `prompt.Prompter` (Choose), `ui.UI`.
- Produces:
```go
type HTTPDoer interface{ Do(*http.Request) (*http.Response, error) }
type Row struct { Version string; LTS bool; EOL string /* "" = none */; Released string; Verified bool }
type Finder struct {
    HTTP HTTPDoer; Distro distro.Distro; UI *ui.UI
    CacheDir string          // default /var/cache/meow-lemp
    EOLURL   string          // default https://endoflife.date/api ; file:// supported like bash (tests)
    TTL      time.Duration   // default 24h
    Now      func() time.Time
    Refresh  bool            // MEOW_REFRESH
}
type Result struct { Rows []Row; Source string } // Source: "live" | "cache" | "stale cache" | "built-in list (offline, repo availability not checked)"
func (f *Finder) Load(ctx context.Context, product string) (Result, error)  // mariadb|mysql|php; rows newest first (version sort, not lexical)
func Status(eol string, today time.Time) string                             // "supported" | "ends soon" (EOL within 6 months) | "EOL"
func (f *Finder) Pick(ctx context.Context, p *prompt.Prompter, name, product, question string, allowEOL bool) (string, error)
func (f *Finder) Show(ctx context.Context, w io.Writer) error               // `meow versions` table
```
  Parse rules as `versions_parse`: PHP only cycles >= 7.4; mariadb only LTS and cycle `1x.`; mysql only LTS. Cache file `<CacheDir>/<product>.<osid><major>.rows`, rows `version|lts|eol|released|verified`. A transient probe error (timeout, 5xx, connection error) is recorded and the result is NOT cached, with a warning. No verified row for this distro/arch is an error (`The official <p> repository has no packages for <os> <ver> on <arch>. Choose another engine/version.`), not a fallback. `Pick` default = newest non-EOL row released at least 6 months ago (else the first); DB presets must be an offered LTS non-EOL release; PHP EOL preset refused unless `allowEOL`; error texts as bash. Embed the fallback with `//go:embed`.

- [ ] **Step 1: Write failing tests** ported from `versions_test.sh` using `httptest.Server` serving `testdata/fixtures/*.json` as `<product>.json` and answering the HEAD probes by path (the Fake distro returns URLs on the test server; 404 for 11.4 and 8.5), a fixed `Now` of 2026-12-03, `t.TempDir()` cache; every `eq` in the bash test becomes an assertion (status values, repo-less 11.4 dropped, newest first, no 5.5, cache written with the right row count, offline uses cache, no cache => built-in fallback with `Verified == false`, transient error not cached, no repo => error, default picks 12.3 / skips too-new with a different `Now` / php default 8.4, preset refusals for EOL/non-LTS/unknown, mysql 9.7 accepted and 9.6 refused, only LTS rows offered, three `LTS` entries). Add `TestSortIsVersionNotLexical` (10.11 above 10.6) and `TestPHPIndexParsedOnce` (one GET for the Packages.gz index across versions, via a request counter).
- [ ] **Step 2-4:** compile failure; implement; tests, vet, staticcheck.
- [ ] **Step 5: Commit** `feat: versions package (port of lib/versions.sh)`.

### Task 6: `fresh`

**Files:** Create `internal/core/fresh/fresh.go`, `internal/core/fresh/fresh_test.go`. Ports `init/lib/fresh.sh`, `init/tests/fresh_test.sh`.

**Interfaces:**
- Consumes: `distro.Distro` (`PkgInstalled`), `svc.Manager` (`Active`, `Enabled`), `state.Store`, `sys.Runner`.
- Produces:
```go
type Checker struct { Distro distro.Distro; Svc svc.Manager; State state.Store; Runner sys.Runner; Root string }
func (c Checker) Check(ctx context.Context) error     // nil on a fresh server; else an error listing every reason as bash: "meow install needs a fresh server. Found:\n    - package installed: nginx ..."
func (c Checker) Reasons(ctx context.Context) []string // the list itself
func (c Checker) RequireInstalled() error             // nil when the state file exists; else error "meow has not set up this server yet. Run: meow install"
```
  Reasons: installed packages nginx apache2 httpd mariadb* mysql* percona* php*; active-or-enabled services nginx apache2 httpd mariadb mysql mysqld php-fpm; listeners on 80/443 (`ss -ltn`, parse the local-address column ending `:80`/`:443`, header skipped); site content under `/var/www` and `/usr/share/nginx/html` (Root-prefixed; only distro default pages `index*.html 404.html 50x.html *.png` are ignored); existing state file; existing `/etc/lemp/env.json`.
- [ ] **Step 1: Write failing tests** per `fresh_test.sh` (read it) with Fake answering pkg/service/ss queries and a temp Root: clean => nil; each reason alone; all reasons listed together in a stable order; default pages ignored but `index.php` flagged; `RequireInstalled`.
- [ ] **Step 2-4:** compile failure; implement; tests, vet, staticcheck.
- [ ] **Step 5: Commit** `feat: fresh-server check (port of lib/fresh.sh)`.

### Task 7: `stack/nginx`

**Files:** Create `internal/core/stack/nginx/nginx.go`, `internal/core/stack/nginx/nginx_test.go`. Ports `init/modules/nginx.sh`, `init/tests/nginx_test.sh`.

**Interfaces:**
- Consumes: `distro.Distro`, `svc.Manager`, `state.Store`, `ui.UI`.
- Produces:
```go
const WebUser = "nginx"
type Layout struct{ Dir string } // default /etc/nginx; Root prefix applied by the caller via Dir
func (l Layout) MainConf() string; VhostDir() string; Vhost(domain string) string; TuneConf() string; Snippets() string; Htpasswd(kind string) string
type Installer struct { D distro.Distro; S svc.Manager; UI *ui.UI; Layout Layout; State state.Store; Runner sys.Runner }
func (i Installer) Test(ctx context.Context) error     // ui.Run "Testing the nginx configuration": nginx -t, then D.NginxFixLabels
func (i Installer) Install(ctx context.Context) error  // title, D.NginxRepo, pkg install nginx, mkdir sites root, D.FirewallOpen, Test, Enable nginx
```
- [ ] **Step 1: Write failing tests** per `nginx_test.sh` plus: layout paths for default and overridden dir; `Install` asserts the ordered `Fake.Lines()` and the directory creation; a failing `nginx -t` returns an error and does not enable the service; dry-run (ui) executes no command.
- [ ] **Step 2-4:** compile failure; implement; tests, vet, staticcheck.
- [ ] **Step 5: Commit** `feat: stack/nginx (port of modules/nginx.sh)`.

### Task 8: `stack/db`

**Files:** Create `internal/core/stack/db/db.go`, `internal/core/stack/db/install.go`, `internal/core/stack/db/db_test.go`. Ports `init/modules/{db,mariadb,mysql}.sh`, `init/tests/db_test.sh`.

**Interfaces:**
- Consumes: `distro.Distro`, `svc.Manager`, `ui.UI`, `secrets.Store`, `secrets.RandPass`, `sys.Runner`.
- Produces:
```go
type Server struct { Engine string /* mariadb|mysql */; Service string; Runner sys.Runner; UI *ui.UI; Creds *secrets.Store }
func (s Server) Client() string                                   // "mariadb" when Engine=="mariadb" else "mysql"
func (s Server) Run(ctx context.Context, desc, sql string) error  // SQL over Cmd.Stdin to the client (never argv, never logged), via ui.Run
func (s Server) Scalar(ctx context.Context, sql string) string    // `<client> -N -e sql`; "" on failure
func (s Server) Version(ctx context.Context) string               // parse `<client> --version` => 11.8.2
type Provisioned struct{ Name, User, Pass string }
func (s Server) Provision(ctx context.Context, name string) (Provisioned, error) // sanitise name to [A-Za-z0-9_], <=32; random 24-char pass; idempotent CREATE DATABASE/USER IF NOT EXISTS + ALTER USER + GRANT + FLUSH; saves `<n>_db_name`, `<n>_db_user`, `<n>_db_password` to Creds
func AssertVersion(ctx context.Context, r sys.Runner, ui *ui.UI, engine, want string) error // dry-run => nil; `<engine> --version` must contain `<want>.` as a release line
type Installer struct { D distro.Distro; S svc.Manager; UI *ui.UI; Runner sys.Runner; Creds *secrets.Store }
func (i Installer) InstallMariaDB(ctx context.Context, ver string) (Server, error)
func (i Installer) InstallMySQL(ctx context.Context, ver string) (Server, error)
```
  MariaDB install: title, repo, install, AssertVersion, enable, then the anonymous-user/test-database cleanup SQL via stdin; MySQL install: repo, install, assert, enable `D.MySQLService()`, `D.MySQLRoot` unless dry-run.
- [ ] **Step 1: Write failing tests** per `db_test.sh` plus: no SQL or password in `Fake.Lines()` while `Fake.Stdins()` holds the SQL; provisioning twice produces the same statements and saves credentials (store read back); name `my-site.com` sanitised; version parse of a MariaDB and a MySQL `--version` banner; `AssertVersion` mismatch error text; install sequences for both engines (ordered command lines) and dry-run mode.
- [ ] **Step 2-4:** compile failure; implement; tests, vet, staticcheck.
- [ ] **Step 5: Commit** `feat: stack/db (port of modules/db, mariadb, mysql)`.

### Task 9: `stack/php` (install, `phpini`, `phpcfg`)

**Files:** Create `internal/core/stack/php/php.go`, `internal/core/stack/php/phpini.go`, `internal/core/stack/php/phpcfg.go`, and `*_test.go` for each. Ports `init/modules/{php,phpini,phpcfg}.sh`, `init/tests/{phpini,phpcfg}_test.sh` (read all). The pre-snippet vhost upgrade is NOT ported here (see Rulings).

**Interfaces:**
- Consumes: `distro.Distro`, `svc.Manager`, `txn.Txn`, `nginx.Layout`, `ui.UI`, `sys.Runner`.
- Produces:
```go
// phpini.go
const IniDefaults = "upload_max_filesize=64M post_max_size=72M max_execution_time=60 max_input_time=60 memory_limit=256M"
type Ini struct{ D distro.Distro; Root string }
func (i Ini) File(ver, layer string) string          // layer tuning|install|user => 98-lemp-tuning.ini | 99-lemp.ini | 99-meow-user.ini under D.PHPIniDir(ver)
func (i Ini) Default(key string) string
func (i Ini) WriteInstall(ver string) error
func (i Ini) Get(ver, key string) string              // user, else install, else tuning layer
func (i Ini) Set(ver, key, value string) error        // user layer, created with its header on first use
func SetKey(path, key, value string) error            // first line setting KEY (active or commented) replaced by "KEY = VALUE" else appended; atomic, mode preserved
// phpcfg.go
var CfgKeys []string                                   // the 12 keys of PHPCFG_KEYS in order
func Valid(key, value string) bool
type Cfg struct{ Ini Ini; Layout nginx.Layout; Txn *txn.Txn; D distro.Distro; S svc.Manager; Root string }
func (c Cfg) Show(ver string) []KV                     // effective values for `meow php show`
func (c Cfg) Set(ctx context.Context, ver string, kv map[string]string) error // validates every key/value first, then txn: write user layer + nginx snippet, commit php-fpm:ver and nginx; invalid => error before touching files
func (c Cfg) WriteSnippet(ver string) error           // client_max_body_size / fastcgi_read_timeout from effective post_max_size / max_execution_time
// php.go
type Installer struct{ D distro.Distro; S svc.Manager; UI *ui.UI; Runner sys.Runner; Ini Ini; Root string }
func (i Installer) Install(ctx context.Context, ver string) error // validate ^[0-9]\.[0-9]+$; repo; error "PHP <v> is not available for <os> <ver>." when D.PkgExists(fpm service) is false; D.PHPInstall; pool .orig backup ONCE; pool user/group/listen.owner/listen.group = nginx and listen.acl_* commented; WriteInstall; D.PHPPost; `<fpm bin> -t`; enable + restart service
```
  Pool edits are line-wise regex replacements equivalent to the bash `sed -E` (idempotent: a second run produces identical bytes).
- [ ] **Step 1: Write failing tests** per the two bash tests (every `eq`), plus: `Install` ordered command lines and pool file bytes before/after on a sample Debian `www.conf` and a Remi one with `listen.acl_users`; second `Install` run leaves the pool unchanged and the `.orig` identical to the first-run original; bad version rejected before any command; `Set` with one invalid value changes nothing; a failing `php-fpm -t` triggers the txn rollback and returns an error; `SetKey` preserves file mode and handles commented keys and missing trailing newline.
- [ ] **Step 2-4:** compile failure; implement; tests, vet, staticcheck.
- [ ] **Step 5: Commit** `feat: stack/php (install, phpini, phpcfg)`.

### Task 10: `tune` — sizing maths

**Files:** Create `internal/core/tune/calc.go`, `internal/core/tune/calc_test.go`. Ports `init/lib/tune.sh`, `init/tests/tune_test.sh`.

**Interfaces:**
- Produces:
```go
type Inputs struct { RAMMB, CPUs int; Role string /* web|shared|db, default shared */; AvgMB int /* default 64 */; HavePHP, HaveDB bool; Engine string; PM string /* "" = default */ }
type Plan struct { DBPool, DBLog, DBConn, DBTmp, DBTables, DBThreadCache, FPMMax, FPMStart, FPMMinSP, FPMMaxSP, OPC, NgxConn int; PMDefault string }
func Calc(in Inputs) Plan
func Detect(readFile func(string) ([]byte, error), cpus func() int, ramOverrideMB, cpuOverride int) (ramMB, cpu int) // /proc/meminfo MemTotal; <=0 or unparseable => 1024 MB / 1 CPU; overrides win
func (p Plan) Report(in Inputs, w io.Writer)  // the same lines as tune_report
```
  Integer arithmetic exactly as bash (truncating division in the same order, `clamp`).
- [ ] **Step 1: Write failing tests:** every case of `tune_test.sh` plus a table over RAM {256, 512, 1024, 2048, 4096, 8192, 16384, 512*1024} x CPUs {1, 2, 4, 256} x roles asserting invariants (all values > 0; `DBPool <= RAM*70/100`; `FPMStart <= FPMMax`; `FPMMinSP <= FPMStart`; `FPMMaxSP >= FPMStart` and `<= FPMMax`; `DBConn >= FPMMax+30` when `HavePHP`), exact expected numbers for three hand-computed rows (1024 MB/1 CPU/shared, 4096 MB/4 CPU/web, 16384 MB/8 CPU/db) taken from running the bash `tune_calc` on the oracle (run it in a container or by hand; state how in the report), `Detect` fallbacks and overrides, and the report text.
- [ ] **Step 2-4:** compile failure; implement; tests, vet, staticcheck.
- [ ] **Step 5: Commit** `feat: tune sizing maths (port of lib/tune.sh)`.

### Task 11: `tune` — writing the config

**Files:** Create `internal/core/tune/apply.go`, `internal/core/tune/apply_test.go`. Ports `init/modules/tune.sh` (read all 156 lines) and the relevant parts of `init/tests/tune_test.sh`.

**Interfaces:**
- Consumes: `Plan`/`Inputs` (Task 10), `distro.Distro`, `db.Server`, `php.Ini`, `nginx.Layout`, `txn.Txn`, `svc.Manager`, `ui.UI`, `sys.Runner`.
- Produces:
```go
type Applier struct { D distro.Distro; Server *db.Server /* nil = no database; named Server because the method DB would clash with a field DB */; PHPVersions []string; Ini php.Ini; Layout nginx.Layout; Txn *txn.Txn; S svc.Manager; UI *ui.UI; Runner sys.Runner; Root string; Storage string /* ssd|hdd */ }
func (a Applier) DB(ctx context.Context, in Inputs, p Plan) error     // writes D.DBConfFile(engine) (bytes as the bash heredoc, mode 0644), D.DBConfInclude, restarts the service and verifies `SELECT @@innodb_buffer_pool_size/1048576` within 10% of p.DBPool; otherwise rolls back the file and restarts again, returning an error
func (a Applier) PHP(ctx context.Context, in Inputs, p Plan) error    // edits pm.* values in each version's pool file and writes the 98-lemp-tuning.ini layer (OPcache size and hardening) under a txn; validates with php-fpm -t
func (a Applier) Nginx(ctx context.Context, in Inputs, p Plan) error  // writes Layout.TuneConf() (worker_connections etc., as bash) under a txn with `nginx -t`
func (a Applier) All(ctx context.Context, in Inputs, p Plan) error    // order as bash: db, php, nginx; dry-run => previews only (ui.DrySkip) and no file written for restarts
```
- [ ] **Step 1: Write failing tests** with Fake + temp Root: DB config bytes for mariadb vs mysql (redo log directive differs) and ssd vs hdd; the verification path (Fake `Scalar` returns 1900 for a 2000 plan => accepted; 100 => rolled back and error, file restored); PHP pool edits idempotent on a sample pool; nginx tune conf bytes; dry-run writes nothing and runs no service command; a failing `nginx -t` rolls back; an error in the DB step stops before PHP and nginx.
- [ ] **Step 2-4:** compile failure; implement; tests, vet, staticcheck.
- [ ] **Step 5: Commit** `feat: tune apply (port of modules/tune.sh)`.

### Task 12: Close out the milestone

**Files:** Modify `docs/GO-MIGRATION.md` (mark milestone 3 done: final package list, the three rulings, and what remains: `phpcfg` upgrade of old vhosts moves to milestone 4; `db_conf` verification on a real server is a VM-test item; `distro` is verified against a real apt/dnf only in the VM test), `internal/cli/deps_test.go` only if the guard needs the new package paths (it walks `./internal/core/...`, so probably no change).

- [ ] **Step 1:** Run `go vet ./... && staticcheck ./internal/core/... ./internal/cli/... && go test ./... -count=1 && make depguard && sh tests/install_test.sh && sh tests/release_test.sh` and expect all green.
- [ ] **Step 2:** Update the doc; **Commit** `docs: milestone 3 done`.
