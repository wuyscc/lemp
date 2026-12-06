# Plan: port meow-lemp (bash) to Go, shipped as `meowlemp-cli` and `meowlemp`

Written for a **new combined repo** that replaces both `meow-lemp/init` (bash CLI) and `meow-lemp/panel` (Go panel, Go 1.27; already has `internal/seal`, `internal/helper`, `internal/env`, `web/`). Workflow: create the new repo, clone the latest `init` and `panel` next to it as read-only references (`../init`, `../panel`), and port from them. Source of truth for CLI behaviour: `init` at commit `4eb74a1` (tag it `bash-final` before archiving). Source of truth for the panel: `panel` at its latest `main`.

## New repo layout (monorepo)
```
go.mod                  module `meow` (imports are `meow/internal/...`); `go 1.27.4` (same pin as `panel/go.mod`; `init` has no Go yet)
cmd/meow/               CLI (thin main; the command tree is `internal/cli`, built on `github.com/spf13/cobra`)
cmd/lemp-panel/         panel server + root helper (moved from panel repo)
internal/core/...       everything the CLI and panel share (packages below)
internal/panel/...      panel-only code moved from panel/internal/{api,auth,server,store,totp,sysinfo,certtest}; `helper` splits: its vhost/site/php/cron logic goes to `internal/core/stack/...`, the rest (socket server, peercred, files, logs, backups, certs, actions) to `internal/panel/helper`; `env` goes to `internal/core/state`; `seal` to `internal/core/secrets`
web/                    SvelteKit UI (moved as-is)
templates/ testdata/golden/   embedded nginx/systemd templates, copied from init/templates; goldens from init/tests/golden (panel/deploy is only temporary, see milestone 0)
tests/parity/           differential tests against ../init (bash oracle), removed after release
install.sh              POSIX bootstrap only
Makefile                release-cli, release-full, web, test
docs/                   this plan, PLAN.md history, ADRs
```
Move history if wanted with `git subtree add` or `git filter-repo` for each old repo; otherwise start fresh and archive the old repos with a pointer in their READMEs. `panel/internal/seal` becomes `internal/core/secrets` (shared, not panel-only). The panel module is `lemp-panel` today, so moving its packages means rewriting every import path (`lemp-panel/internal/...` to `<new module>/internal/...`).

**Dependency boundary:** the panel's third-party deps (`gofiber/fiber/v3`, `modernc.org/sqlite`, `filippo.io/age`, `minio/minio-go/v7`, `pkg/sftp`, all in `panel/go.mod`) must be reachable only from `cmd/lemp-panel` and `internal/panel/...`. CI check: `go list -deps ./cmd/meow` must list none of them; this is what makes the CLI edition's "no sqlite or fiber compiled in" true. `internal/core/...` must not import `internal/panel/...`.

## Context
The bash `meow` is ~2,350 lines (`meow`, 16 `lib/`, 17 `modules/`, 2 `distro/` files) plus 22 test files (~1,140 lines). It works, but: secrets live in a plaintext `0600` file and pass through process arguments and logs in places; the panel re-implements meow's formats (vhost header, `env.json`) and shells out to `meow` for Tools jobs; and install needs jq, awk, sed, curl, openssl on the box. A Go port gives one static binary, typed code, real unit tests (a fake runner instead of PATH stubs), encrypted secrets, and shared packages with the panel. It will **not** make `meow install` noticeably faster: time is spent in apt/dnf downloads and service restarts. Go still shells out to `apt-get`, `dnf`, `systemctl`, `nginx`, `mariadb`; it replaces the orchestration, not those tools.

Decisions made: the CLI framework is `github.com/spf13/cobra` (only `internal/cli` and `cmd/meow` import it; `lemp-panel` keeps its current flag handling); full rewrite released once (milestones below are ordering, not releases); secrets are an encrypted file with the key kept apart; two editions from one Go module.

## Two editions, one repo
| Edition | Contents | Release assets (GitLab release, `.sha256` beside each) |
|---|---|---|
| `meowlemp-cli` | `meow` only (no web assets, no sqlite or fiber compiled in) | `meowlemp-cli-linux-{amd64,arm64}.tar.gz` |
| `meowlemp` | `meow` + `lemp-panel` (the systemd units are not in the tarball; `meow` renders them from `templates/panel/`); `meow install` offers the panel by default and installs it from the same tarball | `meowlemp-linux-{amd64,arm64}.tar.gz` |

- `cmd/meow` (CLI) and `cmd/lemp-panel` (server, helper) both import `internal/core/...`. The panel calls those packages directly instead of `exec meow ...` (today: the exec is `RunTool` in `internal/helper/exec.go`, called at `internal/helper/tools.go:480`; the tool catalog is `internal/server/tools.go`). The panel also re-implements meow's formats: vhost header and `parseVhost` in `internal/helper/vhostfile.go` plus `sites.go`, and `PHPSettings` (`internal/helper/tools.go:51`) mirrors `phpcfg.sh`; these go away in favour of the core packages.
- In the CLI edition `meow panel install` downloads the full-edition panel asset, as today. Old bash servers fetch `lemp-panel-linux-{amd64,arm64}.tar.gz` (+ `.sha256`) from `https://gitlab.com/meow-lemp/panel/-/releases/permalink/latest/downloads` (`init/modules/panel.sh:16`); the bridge release must keep serving that URL and those names. `meow update` stays within the installed edition (it never downloads the other edition's binaries; see Migration for moving an existing panel binary).
- `install.sh` stays a ~40-line POSIX bootstrap: detect arch, download tarball and `.sha256`, verify, install to `/usr/local/bin`, `exec meow`. `MEOW_BASE_URL` and `MEOW_REF` keep working.
- **Edition choice in `install.sh`:** the user picks `meowlemp-cli` (CLI only) or `meowlemp` (CLI + web panel). With a TTY it asks (prompt read from `/dev/tty`, so `curl ... | sh` works). `MEOW_EDITION=cli|full` (new) skips the prompt. With no TTY and no `MEOW_EDITION` it installs `cli` (smaller, no panel; ruling: safe default, panel can be added later with `meow panel install`). The script downloads the matching tarball, so each edition is a separate release asset (below).

**Release (GitLab):** one tag produces one GitLab release carrying both editions: `meowlemp-cli-linux-{amd64,arm64}.tar.gz` and `meowlemp-linux-{amd64,arm64}.tar.gz`, each with a `.sha256`. `make release-cli` and `make release-full` build them (`CGO_ENABLED=0`, `-trimpath`); CI on the tag uploads all eight files with `glab release create` (or the release API) and links them so `.../-/releases/permalink/latest/downloads/<asset>` resolves for `install.sh`. The legacy `lemp-panel-linux-*` asset names are published by the bridge release only.

## Compatibility contract (must not change)
Inputs: `meow help`, the dispatcher in `init/meow`, and `panel/docs/INIT-CONTRACT.md` (what the panel relies on: paths, vhost format, `tools.run` argv and env, credential keys).

**Commands** (exact shapes; unknown command prints usage and exits 1; everything except help and version needs root):
| Command | Shape |
|---|---|
| bare `meow` | `status` if `/etc/meow-lemp/state` exists, else the welcome prompt |
| `help`, `-h`, `--help` | usage |
| `version`, `--version` | `meow VERSION` |
| `install` | no args; driven by prompts or `MEOW_*` presets |
| `tune [--show]` | `--show` previews only |
| `php show [--php VER]`, `php set KEY=VALUE... [--php VER]` | key allowlist and value rules from `phpcfg.sh` |
| `site add DOMAIN [--type php\|static\|wordpress\|laravel] [--php VER] [--db] [--pma] [--root PATH]` | |
| `site list`, `site remove DOMAIN`, `site fix [DOMAIN]`, `site root [PATH]` | |
| `pma install\|remove\|attach DOMAIN`, `composer install` | |
| `wp install DOMAIN [--php VER] [--pma]`, `laravel new DOMAIN [--php VER] [--db] [--pma]` | |
| `ssl DOMAIN [--www]` | |
| `panel install --domain D [--binary PATH]`, `panel remove`, `panel passwd` | |
| `versions [--refresh]`, `update [--check]`, `verify`, `status` | |

**Environment variables.** Prompt presets are part of the contract: every `ask`, `ask_yn` and `choose` reads `MEOW_<NAME>` before prompting, and `MEOW_YES=1` takes defaults.
| Class | Variables | Contract? |
|---|---|---|
| Behaviour | `MEOW_YES`, `MEOW_DRY_RUN`, `MEOW_ALLOW_EOL`, `MEOW_REMOVE`, `MEOW_REF`, `MEOW_BASE_URL`, `MEOW_PANEL_URL` | yes |
| Install presets | `MEOW_DB_ENGINE`, `MEOW_DB_VERSION`, `MEOW_PHP_VERSION`, `MEOW_EXTRAS`, `MEOW_WP_DOMAIN`, `MEOW_LARAVEL_DOMAIN`, `MEOW_PANEL_DOMAIN`, `MEOW_SITES_ROOT` | yes |
| Tuning | `MEOW_ROLE`, `MEOW_AVG_MB`, `MEOW_RAM_MB`, `MEOW_CPUS` | yes |
| App and cert | `MEOW_WP_ADMIN_USER`, `MEOW_WP_ADMIN_EMAIL`, `MEOW_WP_ADMIN_PASSWORD`, `MEOW_WP_TITLE`, `MEOW_SSL_EMAIL`, `MEOW_ACME_STAGING` | yes |
| Other prompt presets | `MEOW_UPDATE`, `MEOW_START_INSTALL`, `MEOW_SSL_CONTINUE`, `MEOW_LARAVEL_CRON`, `MEOW_FIX`, `MEOW_WP_CORE` | yes (the panel already sets `MEOW_YES`, `MEOW_REMOVE`, `MEOW_WP_*`) |
| Paths, logs, cache, test hooks | `MEOW_HOME`, `MEOW_DIR`, `MEOW_CREDS`, `MEOW_NGINX_DIR`, `MEOW_UNIT_DIR`, `MEOW_PANEL_DIR`, `MEOW_TEST_ROOT`, `MEOW_LOG`, `MEOW_CACHE`, `MEOW_DEBUG_*`, `MEOW_EOL_URL`, `MEOW_VERSIONS_TTL`, `MEOW_PMA_VERSION`, `MEOW_WP_CLI_BIN`, `MEOW_COMPOSER_BIN`, `MEOW_SSL_HOOK`, `MEOW_REFRESH`, `MEOW_SHOW_ONLY`, `MEOW_TODAY`, `MEOW_FAILED_CMD`, `MEOW_FAILED_RC` | no: Go replaces them with injected config |

**On-disk formats:** vhost header (`# meow-lemp: type=T php=V|-`, line 2 `# root: BASE`; types `php static wordpress laravel`, plus `panel` for the panel's own vhost; a panel-added `# managed-by:` line is ignored), `/etc/lemp/env.json` schema (`family os nginx_conf_dir sites_root web_user php[] db`), `/etc/meow-lemp/state` keys (`installed version sites_root acme_email`), ownership policy (root:nginx, 640/750, writable dirs), SELinux labels, `99-meow-user.ini` / `meow-php.conf` snippets, htpasswd paths (`/etc/nginx/.htpasswd-<name>`, e.g. `-pma`, `-panel`), certbot deploy hook `renewal-hooks/deploy/meow-lemp-nginx.sh`, credentials file `key=value` names the panel reads (`<d>_db_name|_db_user|_db_password`, `wp_<d>_admin_password`, `pma_htpasswd_user|_password`) until the panel switches to the core packages.

**Output rules:** ASCII and no colour when not a TTY or `NO_COLOR`; spinner and summary on a TTY; masked debug report on failure; dry-run (`MEOW_DRY_RUN=1`) previews every change.

**In-place upgrade:** a server installed by the bash version keeps working after `meow update` replaces the scripts with the binary (see Migration).

## Package layout (Go) and what each replaces
| Package | Replaces | Notes |
|---|---|---|
| `internal/core/ui` | `lib/ui.sh`, `prompt.sh` | spinner, steps, summary, table, prompts via `/dev/tty`, debug report |
| `internal/core/sys` | `run`, `pkg.sh`, `svc_*` | `Runner` interface: real, dry-run (the `is_dry/dry_skip` rule lives here once), fake for tests; `Service` helpers |
| `internal/core/txn` | `lib/txn.sh` | snapshot, `nginx -t` / `php-fpm -t`, reload or roll back |
| `internal/core/distro` | `distro/debian.sh`, `distro/rhel.sh`, `lib/os.sh` | one `Distro` interface, two adapters (real seam); contract test replaces `distro_test.sh` |
| `internal/core/state` | `lib/state.sh`, `fresh.sh` | `env.json` and state file, fresh-server check |
| `internal/core/secrets` | `lib/creds.sh`, `htpasswd.sh`, `rand_pass` | see Secrets; `panel/internal/seal` moves here |
| `internal/core/versions`, `internal/core/tune` | `versions.sh`, `tune.sh` | endoflife.date + repo probe + embedded `versions.fallback`; port the golden maths tests as-is |
| `internal/core/render` + `embed` | `render.sh`, `templates/`, and the panel's `internal/helper/templates/{vhost.conf,pool.conf,php.ini,cron}.tmpl` | `text/template`; the only renderer (see Dedupe below); vhost output must byte-match `testdata/golden` |
| `internal/core/stack/{nginx,php,phpini,phpcfg,mariadb,mysql,db,vhost,site,login,pma,wp,laravel,composer,certbot,panel}` | `modules/*.sh` | keep the deepened shapes from the architecture review: `db` owns the client and provisioning, `login` owns basic-auth logins, site hooks take a `Site` struct (not positional args) |
| `internal/core/extras`, `internal/core/status` | `lib/extras.sh`, `lib/status.sh` | the install-time add-on list and `meow status`; port `extras_test`, `status_test` |
| `internal/core/update` | `lib/update.sh`, `verify.sh`, `manifest.txt` | self-update: download, verify sha256, atomic rename; `meow verify` checks the running binary against the release `.sha256` |

### Dedupe: what both repos own today
| Duplicate | Where | Resolution |
|---|---|---|
| Vhost rendering | `init/templates/vhost-*.conf` (`@NAME@` substitution) vs `panel/internal/helper/templates/vhost.conf.tmpl` (+ `pool.conf`, `php.ini`, `cron`), the panel version adds a `# managed-by:` line and ACME location | `internal/core/render` is the only renderer; delete the header logic in `internal/helper/vhostfile.go` (`parseVhost`) and `sites.go` in favour of `core/stack/vhost`. Gate: byte-match against the copied `testdata/golden` (from `init/tests/golden`) (the panel's extra `managed-by` line is a render option, not a second template) |
| Panel systemd units | `init/templates/panel/lemp-panel{,-helper}.service` and `panel/deploy/*.service` are identical today (verified by `diff`) | one copy under `templates/panel/`, rendered with `BIN`; goldens `testdata/golden/lemp-panel*.service` test it; drop `panel/deploy` |
| `panel-vhost.conf` | only in `init/templates/panel/` (not in `panel/deploy`) | moves to `templates/panel/`; golden `testdata/golden/panel-vhost.conf` stays |
| Release manifest | `init/tools/mkmanifest.sh` + `manifest.txt` | removed, replaced by `.sha256` per asset; `tools/smoke.sh` is kept in spirit as the Docker smoke test (stubbed `systemctl`, runs `meow install`) |

## Secrets
- Store: `/root/.meow-lemp/credentials.enc`, a single AES-256-GCM sealed JSON map (nonce prefix, file name and format version as AAD). Start from `seal.Sealer` (`panel/internal/seal/seal.go`) but it needs extending first, see Sealer extension below.
- Key: 32 random bytes in `/etc/meow-lemp/credentials.key` (0400 root), a different directory from the ciphertext so a copy or backup of `/root` alone reveals nothing. If `systemd-creds` is available (systemd 250+), wrap the key with `--with-key=host` so it is also bound to the machine; fall back to the plain 0400 key file.
- No secret in argv, environment of child processes, or logs: SQL goes over stdin or a 0600 temp file (as `db_run` does now), the debug report masks values, and secret strings are zeroed after use where Go allows.
- Commands: `meow secret list` (names only), `meow secret show NAME`, `meow secret rotate NAME` (db user, basic-auth login), `meow secret export` (prints plaintext to a TTY only). Summary blocks still print a new password once at creation.
- Files that must stay plaintext because the tools need them stay `0600`: `/root/.my.cnf` (Rocky/Alma MySQL root), htpasswd hashes (apr1), wp-config/.env of sites.
- The panel process (`lemp-panel serve`, user `lemp-panel`) reads secrets through the helper socket only and never opens `/etc/meow-lemp/credentials.key`; the root helper (`lemp-panel helper`) does. `serve` keeps its own `<data>/backup.key` for 2FA, notify and backup values.

**Sealer extension** (task in milestone 2). Today `seal.Sealer{Path}` has no AAD (`g.Seal(n, n, plain, nil)`), no format version, and only a key file: the key is created on first use at `Path` with mode 0600 (`O_EXCL`), and the panel puts it at `<data>/backup.key` (`cmd/lemp-panel/main.go:69`, data dir `/var/lib/lemp-panel`), beside the data. It seals 2FA secrets (`internal/auth`), notify channels (`internal/server/monitor.go`) and backup targets (`internal/server/backups.go`). Extend, do not fork:
| Item | Change |
|---|---|
| AAD + version | new sealed format: version byte + nonce + ciphertext, AAD = version and a caller-supplied context (file name for `credentials.enc`, a purpose label for panel values) |
| Key location | `Sealer` takes a key path; core uses `/etc/meow-lemp/credentials.key` (0400 root); the existing mode check (`Perm()&0o077 != 0`) already accepts 0400 |
| `systemd-creds` | optional key wrapping (`--with-key=host`), falling back to the plain key file |
| Compatibility | the old format (no version byte, nil AAD) must still open: `Open` tries the versioned format, falls back to legacy; existing `backup.key` and sealed DB values keep working untouched and are re-sealed lazily on next write. Add a test with a fixture sealed by the current code |

## Milestones (one release at the end)
0. **Bootstrap** (in order; nothing is refactored until step 5 is green). Module name (`meow`) and repo (`https://gitlab.com/meow-lemp/meow`) are decided.
   1. Tag `bash-final` on `init` at `4eb74a1` and `panel-pre-merge` on `panel` at `87468cf` (both repos have no tags today; `git log -1 --format=%h` confirms the commits).
   2. Create the repo. History: `git subtree add` each old repo under `legacy/` only if wanted; otherwise start fresh and keep `../init` and `../panel` as read-only references. Copy `panel/go.mod` (with its require block, and `go.sum`) and change only the `module` line.
   3. Move from `panel` as-is, before any refactor: `cmd/lemp-panel`, `internal/*` (including `internal/seal` and `internal/env`, which are relocated to `internal/core/secrets` and `internal/core/state` only later, per the layout above), `web/`, `deploy/` (temporary; deleted in milestone 4 once the `templates/panel/*.service` goldens pass), `testdata/`, `Makefile`, `.air.toml`, `docs/` (`INIT-CONTRACT.md`, `VM-TEST.md`; both `PLAN.md` files become `docs/history/init-PLAN.md` and `docs/history/panel-PLAN.md`). `panel/.gitignore` merges into the new root `.gitignore`; `panel/README.md` and `panel/CLAUDE.md` (and `init`'s) are rewritten for the monorepo, not copied. Rewrite imports from module `lemp-panel` to the new module (`lemp-panel/internal/...` to `<new module>/internal/...`).
   4. Copy `init/templates`, `init/tests/golden` and `init/tests/fixtures` into the new repo as test oracles (`templates/`, `testdata/golden/`, fixtures beside the tests that use them).
   5. `make web` and `go test ./...` green on the moved tree. Only then start milestone 1.
1. **Scaffold (done; cobra command tree added after):** module layout, `cmd/meow`, CI (`go vet`, `staticcheck`, `go test`), `make release` for both editions and both arches, `install.sh` bootstrap.
2. **Foundations (done):** `ui`, `sys` (with fake runner), `txn`, `state`, `secrets` (including the Sealer extension above), `render`. Port `ui_test`, `txn_test`, `state_test`, `htpasswd_test`, `render_test`.
   Packages: `internal/core/{sys,ui,render,htpasswd,txn,state,secrets}`; `internal/cli/deps_test.go` now also guards every `internal/core/...` package (no fiber, sqlite, age, minio, sftp; none of the panel packages `internal/{panel,api,auth,helper,server,store,sysinfo,totp,certtest}`, matched on the path element). Notes for later milestones:
   - The panel callers (`internal/auth`, `internal/server/monitor.go`, `backups.go`) adopt the `SealCtx` contexts when milestone 5 switches them to `secrets`.
   - The `ui` debug report gets its system probes from the commands that own them.
   - `systemd-creds` key wrapping was only tested against a fake runner on macOS. Verify it in the VM test: systemd 250+, `decrypt` output newline handling, `--newline=no`.
   - The credentials store takes an `flock` on `<path>.lock`.
   - The key file lives at the caller-chosen `Path`; core uses `/etc/meow-lemp/credentials.key`.
   - Rolling the panel back to the m1 binary after this branch has sealed values in the new v1 format makes those values unreadable: the downgrade is one-way. Put this in the release notes.
   - The VM test must check the SELinux label of `env.json` after a rewrite: it is replaced by rename, not rewritten in place, so it takes the directory's default label.
3. **Distro and stack base (done):** `distro` adapters, `versions`, `tune`, nginx, MariaDB/MySQL, PHP, `db`; `phpini` and `phpcfg` live in `stack/php`. Only `phpcfg`'s upgrade of pre-snippet vhosts moved to milestone 4 (see below). Ported tests: `distro`, `versions`, `tune`, `nginx`, `fresh`, `db`, `php`, `prompt`, `fsx`.
   Packages: `internal/core/{osinfo,svc,prompt,distro,versions,fresh,tune,fsx}` and `internal/core/stack/{nginx,db,php}`. `distro` has `debian` and `rhel` adapters plus a `Host` adapter; `versions` embeds `versions.fallback`; `fsx.WriteFile` is the shared atomic writer. The guard in `internal/cli/deps_test.go` covers all of them without change.
   **Milestone 3 notes**
   - Rulings: the `phpcfg` upgrade of old vhosts moves to milestone 4 (it needs `vhost`). `distro` exposes the repo probe URLs; the HTTP probing lives in `versions`. Env presets reach core through a `Getenv` func, never `os.Getenv`. `MySQLRoot` returns the generated password and `stack/db` saves it as `mysql_root_password`; passwords never appear in argv. `error_reporting` accepts only `& | ^` (differs from bash 3.2 on purpose). `nginx.Layout.Dir` is final: callers use `nginx.At(root)` to get a prefixed layout. Dry-run skips file writes and previews instead of writing them like bash.
   - Deliberate deviations from bash: dry-run writes nothing. `Version()` prefers `Distrib X`. Cancelled contexts fail closed (a cancelled probe is never read as "absent" or "unavailable", and `versions.Load` does not cache a truncated list or fall back). `versions` retries once on a transient error and reports a distinct network-error message. `prompt` trims like `read` and accepts an unterminated final line. `fsx.WriteFile` is one shared atomic writer (temp file, fsync, chmod, rename) used by php, tune and distro.
   - VM-test items: apt and dnf behaviour of `distro` on real Debian, Ubuntu and EL; `db_conf` and `tune` verification of `innodb_buffer_pool_size` on a real server; SELinux labels; the MySQL temporary-password flow on EL; the repo probes against live endpoints.
   - Handoff to milestones 4 and 5: the seven independent `Root` fields must all be set from one value at wiring. `MEOW_SHOW_ONLY` and the tune report-only path are the caller's job: call `Plan.Report` alone. `Plan.Report` is plain text (no colours). The error-prefix convention is settled at milestone 5. `Provision`'s 32-character truncation can collide for two long domains, so the `site add` design must handle it. `php set` must not offer `--dry-run`.
   - Deferred minors: `prompt` accepts leading zeros. Test-strength gaps: `randAlnum` (no test for >=248 rejection or short reads), `PHPInstall`/`PHPPost` dry-run, `AssertVersion` with a cancelled context and cleanup-SQL failure, Task 7 title assertion uses `Contains` and no early-failure (`NginxRepo`/`PkgInstall`) test, `TestCancelledContext` does not isolate a nil runner. `db` `Scalar` puts SQL in argv by design. Dry-run wording ("[dry-run] would restart X", no `ok` lines) differs from bash. `fsx.WriteFile` replaces symlinks and does not keep ownership. `tune` tests are thin for non-default average, PM and engine, and for `HavePHP=false`. The "Cannot run" error drops its cause (no wrapping). Also untested: rollback restart after cancel, hdd+mariadb, `DBConfInclude` failure.
4. **Sites and apps:** `vhost`, `site` (add, list, remove, root, fix), `login`, `pma`, composer, WordPress, Laravel, certbot, panel install. Delete the temporary `deploy/` once the `templates/panel/*.service` goldens pass. Port `vhost_test`, `site_test`, `apps_test`, `panel_test`, `extras_test`, `status_test`, `login_test`.
5. **Commands and integration:** `install` flow with steps and extras, `update`, `verify`, `secret`, `status`, welcome prompt; switch the panel from `exec meow` to the core packages: delete `MeowBin` (`internal/helper/server.go:49,95`), the `-meow-bin` flag (`cmd/lemp-panel/main.go:85`), `RunTool` (`internal/helper/exec.go`) and its caller (`internal/helper/tools.go:480`), and the "no installer configured" path in `internal/server/tools.go:148`; replace `CredsFile` reads (`server.go:97`) with the secrets package; re-check unit hardening (see Migration). Port `update_test`, `verify_test`.
6. **Verification and migration:** see below. Release only when all of it passes.

## Verification
- **Parity (differential) tests:** keep the bash repo as an oracle. For each CLI scenario (site add per type, php set, pma attach, fix, tune --show, dry-run), run bash and Go against separate temp roots and diff the written files (vhosts, ini, snippets, state, env.json). The vhost/golden files must be byte-identical.
- **Unit tests** with the fake `Runner` assert the exact command sequences, rollback on `nginx -t` failure, and that no secret appears in any recorded argv or log line.
- **Real servers (VM or systemd containers):** Debian 12, Ubuntu 24.04, Rocky 9, AlmaLinux 9, amd64 and arm64. Run `meow install` with and without extras, `site add --type wordpress --db`, `ssl` (staging), `panel install`, `site fix`, `update`, `secret show`. SELinux enforcing on Rocky/Alma.
- **Migration:** install with the bash version, run `meow update` to the Go binary: sites keep serving, `meow status` and `meow site list` match, credentials are converted (plaintext imported, then securely removed) when there is no panel or the panel is the new binary, and left as plaintext for an old panel until it is replaced, everything under `/opt/meow-lemp` is removed except the `/opt/meow-lemp/meow` symlink until the panel is switched to core packages, `meow verify` passes.
- `go test ./...` and `shellcheck` on the new `install.sh` pass; release assets have matching `.sha256`.

## Migration of existing servers
`meow update` on a bash install: the old updater fetches `install.sh`, which now downloads the Go binary, places it at `/usr/local/bin/meow` (see Symlink order below), removes `/opt/meow-lemp` except the `/opt/meow-lemp/meow` symlink until the panel is switched to core packages, and the first Go run (a) encrypts `/root/.meow-lemp/credentials` into `credentials.enc` and removes the plaintext after verifying it decrypts, but only when no panel is installed or the panel is already the new binary (otherwise the plaintext stays until the panel is replaced), (b) leaves vhosts, state, env.json and users untouched, (c) prints what changed.

**Bridge trigger.** `init/lib/update.sh:13-15` fetches `$base/manifest.txt` and reports "up to date" when it matches the installed one, so it never reaches `install.sh`. The old `init` raw URL must therefore keep serving a `manifest.txt` that differs (for example a new hash for `install.sh`), plus the bridge `install.sh`. The updater runs it as `bash install.sh version`. Removing `manifest.txt` (Dedupe table) applies to the new repo only, not to the bridge. **Requirement for milestone 6:** the old bash updater (`init/lib/update.sh:2,26`) runs `MEOW_BASE_URL=https://gitlab.com/meow-lemp/init/-/raw/main bash install.sh version`. The new `install.sh` honours `MEOW_BASE_URL` and `MEOW_REF`, so reused as-is it would request release assets under the init raw URL and get a 404, a leftover `MEOW_REF=main` would also 404 (`MEOW_REF` now means a release tag), and the edition prompt would appear during `meow update`. The bridge must therefore be a separate script (or `install.sh` must ignore a `MEOW_BASE_URL` matching `*/-/raw/*`), and it must pick `full` when `/opt/meow-lemp/panel/lemp-panel` exists and `cli` otherwise, with no prompt.

**Symlink order.** Today `/usr/local/bin/meow` is a symlink to `/opt/meow-lemp/meow` (`init/install.sh:49`). Writing the Go binary through that link would put it inside `/opt/meow-lemp`, and a bridge link `/opt/meow-lemp/meow -> /usr/local/bin/meow` would then loop. Order: unlink `/usr/local/bin/meow`, rename the new binary into place, then create the bridge symlink.

While the plaintext `/root/.meow-lemp/credentials` still exists because an old panel is present, Go `meow` keeps appending new credentials to it, since the old helper reads that file for values a Tools job just generated. The whole file is converted to `credentials.enc` on the first Go run after the panel is replaced.

**Hazard: the panel breaks after `/opt/meow-lemp` is removed.** Verified in the repos:
- The helper's `MeowBin` defaults to `/opt/meow-lemp/meow` (`panel/internal/helper/server.go:95`) and the Tools page runs it via `RunTool` (`tools.go:480`), with `HOME=/root` (`tools.go:455`).
- Worse, the panel binary itself lives in `/opt/meow-lemp/panel/lemp-panel` (`init/modules/panel.sh:3,56-57`, the units' `ExecStart=@BIN@`), so removing `/opt/meow-lemp` deletes the panel too.
- The helper reads `/root/.meow-lemp/credentials` (`CredsFile`, `server.go:97`) for values a job just generated; after the plaintext is replaced by `credentials.enc` that read fails.
Required, in order:
| Step | Detail |
|---|---|
| Update moves the panel | on a server with the panel, `meow update` puts `lemp-panel` outside `/opt/meow-lemp` (e.g. `/usr/local/bin/lemp-panel`), re-renders both units with that `BIN`, `daemon-reload`, restarts, and only then removes the rest of `/opt/meow-lemp`. Full edition: installs the new panel binary from the tarball. CLI edition with an old panel: moves the existing binary there, no download (update stays within the installed edition) |
| Bridge for old panels | until the panel is switched, everything under `/opt/meow-lemp` is removed except the `/opt/meow-lemp/meow` symlink, which points to `/usr/local/bin/meow` (the Go CLI keeps the same argv contract) so an old helper still works |
| Credentials read | conversion is conditional: convert only when no panel is installed or the panel binary is the new one (full edition replaces it in the same `meow update`). An old panel on the CLI edition keeps the plaintext file, and the conversion runs on the first Go run after `meow panel install` replaces it |
| Final state (milestone 5) | the panel calls core packages directly: no `MeowBin`, no `-meow-bin`, no `RunTool`, no `exec meow` |
| Unit hardening | `panel/deploy/lemp-panel-helper.service` has no `ProtectHome` because Tools jobs run `meow` with credentials in `/root/.meow-lemp` (comment in the unit). Once exec is gone, re-check: the helper still needs `/root/.meow-lemp/credentials.enc` (read and write: `secret rotate` rewrites it) and `/etc/meow-lemp/credentials.key`, so `ProtectHome=yes` and `read-only` both break it; keep it off or use `ProtectHome=tmpfs` with `BindPaths=/root/.meow-lemp`, plus `ProtectSystem` with explicit `ReadWritePaths` for `/etc/nginx`, `/etc/lemp`, `/etc/meow-lemp`, site roots; test on SELinux enforcing |

## Risks and open items for the panel repo owner
- **Auditability:** the bash was readable plain text; the Go binary is not. Mitigate with reproducible builds (`-trimpath`), published `.sha256`, and the source tag per release.
- **Scope:** the distro adapters (repos, keys, SELinux, firewall) carry most of the hidden knowledge; port them from `distro/*.sh` line by line and test on real VMs, not just containers.
- **Resolved: separate binary.** `lemp-panel` keeps its two subcommands, `serve` and `helper` (`cmd/lemp-panel/main.go`), and stays a separate binary for the first release. It keeps the CLI free of fiber and sqlite and keeps the units' `ExecStart` unchanged; revisit a `meow panel serve` subcommand after release.
- **Repo:** `https://gitlab.com/meow-lemp/meow` (decided). `install.sh`, the README and `meow panel install` download from `https://gitlab.com/meow-lemp/meow/-/releases/permalink/latest/downloads/<asset>`; the old `init` and `panel` repos stay under `meow-lemp/` as archived references.
- **Still open at bootstrap:** keeping the old `meow-lemp/init` raw URL alive for one release as a bridge: its `install.sh` must download the Go binary and run as `bash install.sh version`, and its `manifest.txt` must differ from the installed one, or `meow update` reports up to date and never fetches it (see Migration). **Requirement for milestone 6:** the old bash updater (`init/lib/update.sh:2,26`) runs `MEOW_BASE_URL=https://gitlab.com/meow-lemp/init/-/raw/main bash install.sh version`. The new `install.sh` honours `MEOW_BASE_URL` and `MEOW_REF`, so reused as-is it would request release assets under the init raw URL and get a 404, a leftover `MEOW_REF=main` would also 404 (`MEOW_REF` now means a release tag), and the edition prompt would appear during `meow update`. The bridge must therefore be a separate script (or `install.sh` must ignore a `MEOW_BASE_URL` matching `*/-/raw/*`), and it must pick `full` when `/opt/meow-lemp/panel/lemp-panel` exists and `cli` otherwise, with no prompt.
- **Next step after you create the repo and clone `../init` and `../panel`:** start milestone 0 (bootstrap), then milestone 1, then port in the order of the milestones, running the parity tests against `../init` as each package lands.
- **Honest benefit check:** expect no meaningful speedup. The wins are one binary with no runtime deps, testability, shared code with the panel, and the secrets handling above.

## CLI framework (cobra)
- `internal/cli.NewRoot(stdout, stderr)` builds the `cobra.Command` tree; `cli.Run(args, stdout, stderr) int` executes it and is what `cmd/meow` and the tests call, so commands are testable without a process. Cobra's own error and usage printing is silenced (`SilenceErrors`, `SilenceUsage`); `Run` prints `meow: <error>` to stderr and the usage only for an unknown command, exit 1, as bash did.
- Help groups mirror the bash `usage()`: Setup, Sites, Apps, Info. Commands not yet ported are stubs that exit 1 with `<name>: not yet implemented in this build`; each later milestone replaces its stubs with real subcommands in its own file under `internal/cli/` (one file per command group, no logic in the command definitions beyond flag parsing and calling `internal/core/...`).
- Compatibility: `meow version`, `--version`, `help`, `-h/--help` and bare `meow` keep their behaviour (bare `meow` shows status or the welcome prompt from milestone 5; until then it prints help). The `MEOW_*` environment variables stay the contract (see Compatibility contract): a command reads its flag first, then the env var, then the default, in one place (a small helper in `internal/cli`), never `os.Getenv` inside `internal/core`. Cobra's default `completion` command is disabled to keep the surface identical to bash.
- Dependency boundary: cobra, `spf13/pflag` and `mousetrap` are allowed in `cmd/meow` (none is on the forbidden list); `internal/core/...` must not import cobra, so the core stays reusable by the panel.
- Add to the guard: `TestNoCoreForbiddenDeps` also forbids `github.com/spf13/cobra` under `internal/core/...`.
