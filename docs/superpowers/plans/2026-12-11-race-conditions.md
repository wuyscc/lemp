# Prevent race conditions across meow's CLI, panel helper and update

## Context

The user asked me to check three resume gaps left from the install-UX work, and then to prevent race conditions across the whole app:
- concurrent installs overwrite each other's pending-apps record
- a stale record reinstalls apps that were since installed by hand
- WordPress and Laravel choices made only through env variables aren't recorded

Exploration found no lock shared by the root CLI `meow`, the root daemon `meow-helper` (panel RPCs and background jobs) and `meow update`. The existing flocks guard single resources (install dir, one domain, site DB journal, secrets, cron dir). The helper's `Server.mu` works only in-process, and tool, PHP and backup jobs bypass it.

Real races:
1. Overlapping nginx/PHP config transactions (`internal/core/txn`): one process can validate or reload another's half-written files, or roll back over another's change.
2. Lost updates: the env.json PHP list is rebuilt from a stale `s.Env` (`stack/php_lifecycle.go:63-73`), and `State.Set` does an unlocked read-modify-write (`state/state.go:50-61`).
3. The install lock is released before optional apps run. `--extras-only` and `--resume` (apps) never take it, so pending-apps.json is unlocked. `meow update` can also run during an install.
4. Helper per-domain check-then-write (`helper/sites.go:185-201`) skips the site lifecycle lock, and backup restore takes no domain lock.
5. `secret rotate` changes the MySQL password and then the creds without the site-DB lock.
6. apt fails right away when another process holds the dpkg lock.

**User decisions:** targeted locks, so the panel stays usable during long jobs (not one host-wide lock). Execution uses subagent-driven development on branch `ux/install-cli`: one implementer per task, a review after each, and a final whole-branch review.

## Lock design: new package `internal/core/hostlock`

Imports only `meow/internal/core/sys` and `golang.org/x/sys/unix`, so `state`, `isolation`, `txn` and `db` can all use it.

```go
type Rank int        // lock order (ADR 0001)
type Spec struct { Path string; Dir bool; HolderFile, Label string; Rank Rank }
type Options struct { Wait time.Duration; OnWait func(Holder, time.Duration); Poll time.Duration }
type Holder struct { PID int; Op string; Since time.Time; Alive bool }
func Acquire(ctx context.Context, s Spec, o Options) (context.Context, func(), error)
func Held(ctx context.Context, path string) bool
func WithOp(ctx context.Context, op string) context.Context
func SetProcessOp(op string)
func MarkHelperMutex(ctx context.Context) context.Context
func Path(root, name string) string // sys.NewRoot(root).Path("var/lib/lemp/locks/"+name+".lock")
func Config(root string) Spec; func State(root string) Spec
var ErrBusy, ErrLockOrder error; type BusyError struct{ Label string; Holder *Holder; Waited time.Duration; Self bool }
```

**Re-entry is tracked through the ctx, not the process.** The helper runs RPCs and jobs on separate goroutines, so a process-wide counter would let them both into the critical section. Each acquisition opens a new fd, so flock excludes siblings even in one process. Re-entry happens only when ctx already carries the token.

**Rank check at runtime.** Acquiring a lock whose rank is ≤ one already held returns `ErrLockOrder`. This also forbids holding two site locks at once.

**Acquisition loop.** Loops on `flock(LOCK_EX|LOCK_NB)`, retrying on EINTR, with a poll and backoff. It stops on success, `ctx.Done()`, or when `Wait` runs out. `OnWait` fires once after 1s, which is how the CLI prints "Waiting for …".

**Holder info and errors.** The holder JSON `{pid, op, since}` is written into the lock file (or into `HolderFile` for Dir locks). Liveness is checked with `kill(pid,0)`; a dead or unparseable holder shows as "an unknown process". If this pid holds the lock, the error sets `Self=true` ("held by this process"). Example error: `the nginx/PHP configuration is locked by "meow site add example.com" (pid 123, running 40s); gave up after 2m0s`. Existing fail-fast prefixes stay the same, e.g. "another stack installation is in progress …".

**Op labels.** The CLI uses `SetProcessOp(command path + first arg)`, and the first arg only when it is a valid domain; never the full argv, which can hold secrets. Helper RPCs use `"panel: <action> <domain>"` and helper jobs `"panel job <tool> <target>"`.

**Lock directory.** `/var/lib/lemp/locks/` (0700 dir, 0600 files). It is in the helper's `StateDirectory=lemp` (templates/panel/meow-helper.service), so it persists. `/run/lemp` is removed when the helper stops, and `/run/lock` is world-writable, so neither works.

### Lock order (docs/adr/0001-locking.md, linked from GLOSSARY.md)

Take locks only in this order (lowest number first) and hold at most one site lock:

1. **Install:** flock on the `/etc/meow-lemp` dir, fail fast.
2. **Release install:** flock on the bin dir, fail fast.
3. **Site lifecycle** `/var/lib/lemp/site-locks/<domain>`
4. **Helper `Server.mu`:** a marker only.
5. **Site account** (subprocess)
6. **Cron dir** `/etc/cron.d`
7. **Config** `locks/config.lock`
8. **Site DB** `<creds>.site-db.lock`
9. **State** `locks/state.lock`
10. **Leaves:** secrets store, package cache, hostdb backup dir, statecutover, dpkg.

Rules:
- **A.** A subprocess never takes a lock its parent holds, because ctx does not cross exec. This applies to `meow isolation account *`, `meow php ext *` and the certbot renew hook.
- **B.** Never run apt or ACME while holding the config lock. The one exception is certbot `--nginx`.
- **C.** `context.WithoutCancel` keeps the token; a fresh `context.Background()` inside a locked chain does not.

**Wait times:**

| Lock | CLI | Helper RPC | Helper job |
|---|---|---|---|
| install | fail fast | n/a | n/a |
| site | 2m | deadline − 5s, taken before `mu` | 2m |
| config | 2m | min(20s, deadline − 5s), under `mu` | 2m |
| site DB | 2m | deadline − 5s | 2m |
| state | 30s | 30s | 30s |

Busy waits in the helper map to the existing `rpc.CodeBusy`, with the holder named.

## Tasks

**Dependencies:** T1 → T2 → T3 → T4 → T5 → T6 → T7 → T8, run in this order. T8 edits install.go after T4.

### Task 1: hostlock package and locking ADR
- **Files:** `internal/core/hostlock/{hostlock.go,holder.go,order.go,hostlock_test.go}`, `docs/adr/0001-locking.md`, `GLOSSARY.md`. The GLOSSARY entries are Install lock, Site lifecycle lock, Config lock and State lock, each linking to the ADR.
- **Scope:** the API, behaviour, ranks, lock order, wait table and rules above. Nothing calls it yet.
- **Tests:** real flocks in `t.TempDir()`:
  - A second fd blocks, then gets the lock after the first releases.
  - On timeout, `BusyError` names the op and pid. Fail-fast returns immediately.
  - Re-entry through ctx is a no-op, while sibling ctxs exclude each other. Cancelling ctx stops the wait.
  - Rank violations and two site locks give `ErrLockOrder`.
  - Dir mode with `HolderFile` works. A stale dead-pid holder reads as unknown.
  - A subprocess re-exec (`GO_HOSTLOCK_HOLDER`) holds the lock; the parent sees the child's pid, kills it, then acquires.
- **Commit:** `feat(core): add hostlock for named cross-process locks with holder info`

### Task 2: Move the install, site lifecycle and site DB locks onto hostlock
- **Files:**
  - `internal/core/state/install.go`
  - `internal/core/isolation/purge.go`
  - `internal/core/stack/db/site.go`
  - `internal/core/stack/install.go:~251`
  - `install_resume.go:~80`
  - `stack/site/{isolated.go,manage.go}`
  - `internal/panel/helper/cron.go:~86`
  - affected tests
- **Install lock:** `LockInstall(ctx)` and `LockInstallResume(ctx)` return `(ctx, release, err)`. They take a Dir lock with `HolderFile=Path(root,"install-holder")`. Keep the error prefix and keep returning ErrNotExist when there is nothing to resume.
- **Site lifecycle lock:** `isolation.LockLifecycle(ctx, root, domain)` keeps its path, gets rank Site and waits 2m. Leave `lockAccount` unchanged.
- **Site DB lock:** `lockSiteDB` becomes the exported `db.LockSiteCredentials(ctx, credsPath)`, used by `Provision`.
- **Passing the ctx down:** callers pass their ctx. Stack `install`/`ResumeInstallWithProgress` use the returned ctx from then on, so nested calls re-enter.
- **Tests:**
  - The existing "while locked" install test passes.
  - A stack install that already holds the lock in its ctx re-enters rather than failing with "in progress".
  - A LockLifecycle timeout names the holder.
  - Provision blocks while `LockSiteCredentials` is held.
- **Commit:** `refactor(state): move install, site lifecycle and site DB locks onto hostlock`

### Task 3: Config lock for every nginx/PHP transaction
- **Files:** `internal/core/txn/txn.go` and all `Txn.Begin` callers. Representative callers:
  - `tune/apply.go`, `isolation/host.go:357`, `stack/panel/panel.go:338,517`, `php/phpcfg.go:324`, `site/isolated.go:716`, `pma/pma.go:279,519`
  - `stack/stack.go:~234`
  - `panel/helper/{txn.go,site_account.go,actions.go}`
  - `stack/certbot/certbot.go`
- **Txn changes:** `Txn.WithLock(root)` turns locking on; without it there is no lock, so unit tests keep working. `Begin(ctx, files...)` and `Transact(ctx, …)` take the config lock before snapshotting. `end()` releases it on every exit: commit, rollback, failed check, no change, or a failed reload. A successful `Check` keeps holding it.
- **Turn it on and audit:** `stack.Txn()` and the helper's txn constructors call `WithLock`. Audit every Begin for a matching Commit or Rollback.
- **Callers outside txn:**
  - `site.dropConfigs` calls `Begin` before it deletes files.
  - `certbot.SSL` takes the site lock, then config, around the certbot `--nginx` run only.
  - The helper's `nginxTestReload`, `svcTest` and `svc.control` (reload/restart of nginx and php-fpm) take config with the 20s cap.
- **Renewal hook:** wrap its nginx reload in `flock -w 120 /var/lib/lemp/locks/config.lock`, with a fallback when `flock` isn't available.
- **Not locked:**
  - helper `fs.write_atomic`, which writes only into jailed site roots
  - the package phases of PHP install/remove; each txn inside them locks on its own
- **Tests:**
  - A second acquirer gets Busy during a txn and succeeds after each kind of exit.
  - With two concurrent txns, the second's `nginx -t` runs only after the first commits (assert the order on the fake runner).
  - certbot `--nginx` runs while config is held.
  - A helper reload while config is held externally returns `CodeBusy` naming the holder.
  - `stack.Txn()` and the helper txns have locking turned on.
- **Commit:** `fix(txn): serialize config transactions across processes with a config lock`

### Task 4: Install lock over the whole install, extras and resume; update respects it
- **Files:** `internal/cli/install.go` (`runInstall`, `installExtrasOnly`, `resumeInstall`, `savePendingApps`), `internal/core/state/pending_apps.go`, `internal/core/update/installation.go`, tests.
- **Fresh install:** a non-dry `runInstall` takes `LockInstall(e.ctx)` before `CheckInstallFresh` and runs the rest with the locked ctx, so the stack install and the extras re-enter.
- **Resume:** `resumeInstall` takes `LockInstallResume` first. On ErrNotExist it continues without the lock. The lock then covers the core resume, `LoadPendingApps` and `resumePendingApps`.
- **Extras only:** `installExtrasOnly` takes `LockInstall` after `loadInstalled`. The resume path re-enters it.
- **Record writes:** `WritePendingApps(ctx, apps)` returns an error unless `hostlock.Held(ctx, installPath)`.
- **`meow update`:** a non-read-only update on an installed host takes the install lock fail-fast before the release lock and holds it until `close()`. Error: `an install is in progress (…); run meow update after it finishes`. `--check` skips the lock.
- **Tests:**
  - `install --extras-only` and `--resume` while the lock is held both fail and name the holder.
  - A fail-fast lock attempt made during an extra's install gets Busy.
  - `WritePendingApps` without the lock returns an error.
  - update with the lock held fails, while `--check` succeeds.
  - The existing install, recovery and PTY tests still pass.
- **Commit:** `fix(install): hold the install lock for the whole install, including extras and resume`

### Task 5: Locked state and env.json updates, with PHP list deltas
- **Files:** `internal/core/state/state.go`, `internal/core/stack/php_lifecycle.go`, `stack/certbot/certbot.go:~216`, `stack/pma/pma.go:~311,547`, tests.
- **State file:** `Set` does its read-modify-write under the state lock (30s). New `SetIfUnset(key, value) (bool, error)` is used for `acme_email`. `WriteInstalled` also takes the lock.
- **env.json:** new `UpdatePHPList(edit func([]PHP) ([]PHP, error)) (*Env, error)` re-reads env.json under the lock, applies the edit, writes it atomically and refreshes `s.Env`. The PHP list changes become deltas on the fresh list:
  - install: idempotent append
  - remove: drop the version, rechecking "only installed version" against the fresh list
  - default: move to the front, failing if the version is gone
- **Compatibility:** `UpdatePHP` stays as a wrapper.
- **Tests:**
  - 20 concurrent `Set`s on distinct keys all survive.
  - Concurrent `SetIfUnset`: exactly one wins.
  - Two Stacks with a stale Env each add a version, and both versions survive.
  - Making a version default on a stale Stack, after another removed it, fails.
  - Remove is refused when the fresh list has one entry.
- **Commit:** `fix(state): lock state and env.json updates and apply PHP list changes as deltas`

### Task 6: Site lifecycle lock for per-domain panel actions
- **Files:** `internal/panel/helper/{server.go,cron.go,backup.go,site_account.go}`, tests.
- **Locked actions:** `Handle` gets a `domainLocked` table: nginx.write_vhost/delete_vhost, site.serving, php.write_pool/delete_pool, cert.issue/renew/upload/remove, cron.write, site.create/remove/database. Confirm these action names against the registry.
- **Lock before `mu`:** for those actions, decode and validate the domain, then take `LockLifecycle(WithOp(ctx,…))` with a wait of deadline − 5s. This happens **before** `s.mu.Lock()`, so other panel actions keep running while it waits. Busy maps to `CodeBusy`: "site example.com is being changed by …".
- **Lock-order guard:** after taking `mu`, wrap ctx with `MarkHelperMutex`, so a later site lock under `mu` fails with `ErrLockOrder`.
- **cron.write:** drop its own lock; the table now covers it.
- **backup.restore** (no `mu`): take the site lock after validating args, re-read the registry entry, and return `CodeSiteIdentityChanged` if it changed. It later calls `ownsDBs`, which takes `mu`, keeping the order site → mu.
- **Tests:**
  - With the site lock for a.com held, a vhost write for a.com returns Busy naming the holder, while `fs.list b.com` finishes in under 200ms.
  - Releasing the lock mid-wait lets the write succeed.
  - site.create and site.remove don't deadlock on themselves.
  - backup.restore returns Busy while the site lock is held.
  - `ErrLockOrder` is raised under `MarkHelperMutex`.
  - Existing cron and site tests pass.
- **Commit:** `fix(helper): take the site lifecycle lock for per-domain panel actions`

### Task 7: secret rotate under the site DB lock; apt waits for dpkg
These are two commits.
- **secret rotate:**
  - Add `db.RotatePassword(ctx, user, host, store)`, which holds `LockSiteCredentials` while it changes the MySQL password and then updates the store.
  - `internal/cli/secret.go` `rotateDBUser` uses it.
  - Test: while the lock is held, rotate times out naming the holder, and the runner never sees `ALTER USER`.
  - Commit: `fix(cli): rotate database passwords under the site database lock`
- **apt:**
  - Every apt-get call gets `-o DPkg::Lock::Timeout=300`: `distro/debian.go` (`aptPackages`, `PkgUpgrade` ×2, `PkgRefresh`) and `packages/packages.go:~137`.
  - Raw `dpkg --remove` (`packages/php_extensions.go:76`): switch it to `apt-get … remove` if that keeps the same behaviour, otherwise record it in the ADR.
  - RHEL/dnf needs no change because dnf already waits; add a comment saying so.
  - Update the tests that assert apt arguments, and add one that checks the timeout option.
  - Commit: `fix(distro): wait for the dpkg lock instead of failing`

### Task 8: Resume skips installed apps and keeps WordPress/Laravel choices
- **Files:** `internal/core/state/pending_apps.go`, `internal/cli/install.go` (`pendingAppRecords`, `resumePendingApps`, `prepareInstallExtras`), `internal/core/stack/extras.go`, `stack/composer/composer.go`, tests.
- **Record fields:** `PendingApp` gains `WordPress *PendingWordPress` (`Core bool`, `AdminUser`, `AdminEmail`, `Title`) and `LaravelScheduler *bool`, both omitempty so old records still load. The password is never a field.
- **Presets on resume:** `resumePendingApps` sets `MEOW_WP_CORE`, `MEOW_WP_ADMIN_USER`, `MEOW_WP_ADMIN_EMAIL`, `MEOW_WP_TITLE` and `MEOW_LARAVEL_CRON` only when the env leaves them empty, the same way it handles domains.
- **Installed check:** new `(*Stack).ExtraInstalled(name, domain)`:

  | App | Counts as installed when |
  |---|---|
  | pma | `PMA().Installed()` and `State.Get(pma.StateKey) == domain` |
  | composer | new exported `(*composer.Manager).Installed()` |
  | certbot | `LookPath("certbot")` succeeds |
  | panel | `Panel().Domain() == domain` |
  | wp, laravel | the registry has an active entry for the domain and the vhost `type` matches |

- **Skipping:** `resumePendingApps` prints `Already installed: <label>; skipping`, trims the record (under the install lock) and continues. If every app is skipped, it clears the record and prints the "Nothing to resume" line.
- **Tests:**
  - An old-format record loads.
  - A record never contains the password, even with `MEOW_WP_ADMIN_PASSWORD` set.
  - Recorded presets don't override the env.
  - For each app, an installed one is skipped and no install command runs.
  - pma installed on a different domain is not skipped.
  - When every app is skipped, the record is removed.
- **Commit:** `feat(install): skip apps that are already installed when resuming and keep WordPress and Laravel choices`

## Execution

- **Plan file:** copy this plan into `docs/superpowers/plans/2026-12-11-race-conditions.md`, keeping the Task headings, and commit it.
- **Run:** use superpowers:subagent-driven-development on `ux/install-cli`, the same as Batch 2: per-task implementer and review, a ledger, then a final opus whole-branch review and one fix wave.
- **Global constraints for every task:**
  - Commits follow AGENTS.md and end with `Co-Authored-By: Claude Sonnet 5.5 <noreply@anthropic.com>`.
  - No `MEOW_*` behaviour changes beyond what is listed.
  - Lock errors always name the holder.

## Verification

- **Per task:** `go vet ./internal/...`, then `go test ./internal/...`. Also run the hostlock, txn, state and helper packages with `-race -count=3`. Run `python3 tests/installer_pty.py` after Tasks 4 and 8, and `sh tests/install_test.sh` at the end.
- **Offline:** run the suite again with `HTTPS_PROXY=http://127.0.0.1:9`.
- **Manual on a VM** (docs/VM-TEST.md):
  - Run `meow site add a.com` together with a panel vhost edit for b.com: both succeed.
  - Run `meow ssl a.com` while saving a.com in the panel: the panel shows busy with the holder.
  - Run two `meow install --extras-only` at once: the second fails fast and names the first.
  - Run apt during `meow php install`: it waits instead of failing.
  - `ls -l /var/lib/lemp/locks` shows a 0700 dir and 0600 files.

## Risks and trade-offs

- **Leaked config lock:** a helper Begin without Commit or Rollback blocks CLI txns until the helper restarts. The error names the helper pid and op, and Task 3 audits every Begin.
- **Panel waits:**
  - Config waits happen under `mu`, capped at 20s. They can queue panel actions during certbot `--nginx`, `meow tune` or `isolation enable`. Moving config acquisition before `mu` is a possible follow-up.
  - Domain waits don't hold `mu`. They return Busy after about 55s.
- **Behaviour change:** `LockLifecycle` and the site DB lock used to wait forever. The CLI now gives up after 2m.
- **Ctx threading:** a `context.Background()` inside a locked chain waits on itself until the timeout, which the error then reports as "held by this process".
- **Mixed versions during `meow update`:** the old helper runs without locks until finalize restarts it, and holders from older binaries show as "unknown".
- **Old apt:** `DPkg::Lock::Timeout` needs apt 1.9.11 or later; older apt ignores it. Raw `dpkg` may stay uncovered.
- **Follow-ups (listed in the ADR, out of scope):**
  - `RemovePHP` checks site usage, and a concurrent site add can slip past that check.
  - helper `dbuser.set_password` vs `Provision`
  - pma install vs a site add on the same domain
  - `meow panel setup` outside the install lock
