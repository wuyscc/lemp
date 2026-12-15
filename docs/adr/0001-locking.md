# Named host locks with a fixed lock order

The root CLI `meow`, the panel's root helper `meow-helper` and `meow update` all change the same nginx/PHP configuration, state files, sites and databases, but they shared no lock. So we use targeted, named flock locks from `internal/core/hostlock` instead of one host-wide lock, so the panel stays usable during long jobs. Each lock records its holder (`{pid, op, since}`) so a busy error can name the process and the operation that holds it.

## Decisions

- **Lock files live in `/var/lib/lemp/locks/`** (dir 0700, files 0600). That directory is inside the helper's `StateDirectory=lemp`, so it persists. `/run/lemp` is removed when the helper stops, and `/run/lock` is world-writable, so neither is used.
- **Re-entry is tracked through the ctx, not the process.** The helper runs RPCs and jobs on separate goroutines, so a process-wide counter would let both into the critical section. Every acquisition opens its own fd, so flock excludes sibling ctxs even within one process. Acquiring a lock the ctx already carries is a no-op.
- **The lock order is checked at runtime.** Acquiring a lock ranked at or below one the ctx already holds returns `ErrLockOrder`. This also forbids holding two site locks at once.
- **Errors name the holder.** For example: `the nginx/PHP configuration is locked by "meow site add example.com" (pid 123, running 40s); gave up after 2m0s`. A dead or unreadable holder shows as "an unknown process", and a holder in this same process as "held by this process". Fail-fast locks keep their existing message prefixes, such as "another stack installation is in progress".
- **Op labels never carry the full argv**, which can hold secrets. The CLI records its command path plus the first argument only when that argument is a valid domain. Helper RPCs record `panel: <action> <domain>` and helper jobs `panel job <tool> <target>`.

## Lock order

Take locks only in this order, lowest first, and hold at most one site lock.
The list numbers them 1–10; in code (`hostlock.Rank`) the same order is ranked 10–100 in steps of ten, leaving gaps for new locks.

1. **Install lock**: flock on the `/etc/meow-lemp` dir, fail fast.
2. **Release install lock**: flock on the bin dir, fail fast. It is a plain flock taken by `meow update`, not a hostlock lock, so the runtime rank check does not see it; its order holds by construction, because the updater takes it only after the install lock and before anything else.
3. **Site lifecycle lock**: `/var/lib/lemp/site-locks/<domain>`.
4. **Helper `Server.mu`**: a marker in the ctx only.
5. **Site account lock** (taken by a subprocess).
6. **Cron dir lock**: `/etc/cron.d`.
7. **Config lock**: `locks/config.lock`.
8. **Site DB lock**: `<creds>.site-db.lock`.
9. **State lock**: `locks/state.lock`.
10. **Leaves**: secrets store, package cache, hostdb backup dir, statecutover, dpkg. These are legacy flocks (and dpkg's own lock), not hostlock locks, so the runtime rank check does not cover them. Each is taken last and held only around its own short operation.

## The install lock

The CLI holds the install lock across a fresh `meow install`, `meow install --extras-only`, and `meow install --resume`, which covers both the core resume and the optional apps still pending. The optional apps that a fresh install sets up run under the same hold. A dry-run takes no lock.

`meow update` takes the install lock fail fast, before the release install lock, unless it runs with `--check` or as a dry-run. It treats the host as installed when `/etc/meow-lemp` exists; without that directory there is no install to exclude and it takes no install lock. A busy install lock makes the update stop with "an install is in progress (…); run meow update after it finishes".

`meow packages upgrade` (a package upgrade, LEMP or `--system` scope) takes the install lock fail fast too, so an install, a resume, `meow update` or another package upgrade cannot interleave with it. A busy install lock stops it with "an install, update or package upgrade is in progress (…); try again after it finishes", naming the holder. It holds the lock across the metadata refresh, apt or dnf, the service restarts and the package check refresh; a dry-run takes no lock and runs nothing. Following rule B, apt runs first and outside the config lock. Afterwards the database restart (EL only) takes no lock, and only the nginx and PHP-FPM reloads take the config lock, with the 2m wait.

The panel starts the same upgrade as the helper job `packages.upgrade`, recorded as `panel job packages.upgrade <scope>` and single-flight with the other tools jobs. The job runs `meow packages upgrade --yes [--system]` in its own transient unit (`systemd-run --wait --pipe`, unit `meow-pkg-upgrade-<id>`), because the helper's sandbox cannot write where dpkg does and apt must not die with the helper. The CLI takes the install lock itself (rule A) and exits with status 75 when it is busy; the job then fails with `error_code` `busy`, its output naming the holder. A 409 `busy` when starting the job means instead that another tools job is running. When the job stops following (its 3h follow limit or a helper stop) it leaves the unit running and says so; it never stops the unit. `meow packages upgrade` ignores SIGPIPE, so once the helper's end of the output pipe closes its writes fail quietly and it still reloads the services and refreshes the package check; that later output is lost, and the CLI log keeps it. Inside, apt and dnf run with a ctx that a signal does not cancel, so Ctrl-C or SIGHUP reaches them as a signal they handle, never as a SIGKILL. The database is restarted only on EL; Debian's maintainer scripts restart it.

## ClamAV jobs

ClamAV installation holds the Install lock before the ClamAV worker lock. Package installation runs outside the Config lock. Signature updates and scans hold the ClamAV worker lock. Scans take one Site lifecycle lock at a time, after the worker lock. The launcher serializes admission and leaves worker lock acquisition to the new process.

## Native firewall trials

The CLI can install prerequisite packages before staging a native firewall trial. Package installation and distribution package scripts run outside the Config lock and are independent of confirmation. The trial rechecks host readiness under the Config lock before reserving recovery and loading the temporary rules.

Confirmation takes the Config lock and records the previous managed Fail2ban files and, when applying the base jails, whether Fail2ban was running and disabled. Managed jail writes and activation follow that record. Recovery can then restore the prior settings after a failed or interrupted confirmation. Normal hardening and installation use the same lock for managed Fail2ban writes and activation, after checking for a pending trial.

## Rules

- **A.** A subprocess never takes a lock its parent holds, because the ctx does not cross exec. This applies to `meow isolation account *`, `meow php ext *` and the certbot renew hook.
- **B.** Never run apt or ACME while holding the config lock. The one exception is certbot `--nginx`.
- **C.** `context.WithoutCancel` keeps the lock token; a fresh `context.Background()` inside a locked chain does not.

## Wait times

| Lock | CLI | Helper RPC | Helper job |
|---|---|---|---|
| install | fail fast | n/a | fail fast (`packages.upgrade`, taken by its `meow packages upgrade` unit) |
| site | 2m | min(deadline, `cfg.Timeout`) − 5s, taken before `mu` | 2m |
| config | 2m | min(20s, deadline − 5s), under `mu` | 2m |
| site DB | 2m | min(20s, deadline − 5s), under `mu` | 2m |
| state | 30s | 30s | 30s |

The helper RPC site wait is capped at the default request budget (`cfg.Timeout`, 60s) less 5s, not only at the request's own deadline. `cert.issue` and `backup.restore` get longer deadlines for their work, but the panel calls them with a shorter client timeout; without the cap a busy site lock would outlast that timeout and the panel would never see the busy error. `site.database` takes the site DB lock itself under `mu` with the config wait, then provisions with that ctx so the provisioning code re-enters it. `dbuser.set_password` gets the same lock from inside the db module: the helper sets the server's credentials store and the config wait, and `SetPassword` takes the lock (re-entering when the ctx holds it; a dry-run takes none). The CLI's `meow db user passwd` no longer wraps it by hand. `meow site remove --delete-db` drops the site's database after the site is retired, while it still holds the site lock: `DropSite` takes the site DB lock (waiting the CLI's 2m) around reading the site's credentials, dropping the database and account, and forgetting the credentials. A busy site DB lock fails only the drop: the site stays removed and the error names the holder. `site.remove` with `delete_database` does the same under the site lock and `mu`: the helper sets the credentials store and the config wait, and a busy site DB lock comes back as the database warning, naming the holder.

A busy wait in the helper maps to `rpc.CodeBusy`, with the holder named. In the CLI only the config lock (in a transaction, or while the server migration that `meow update` and other commands run writes the default nginx vhost) and the certbot config wait print "Waiting for …" once the wait passes one second. The site, site DB and state locks wait silently, up to 2m, 2m and 30s, and then fail naming the holder. A busy config lock can also make any CLI command's pre-run migration (on a host that still lacks `00-default.conf`) wait up to 2m and then fail with the busy error naming the holder.

## The certbot renewal hook

The deploy hook that certbot runs after a renewal (`/etc/letsencrypt/renewal-hooks/deploy/meow-lemp-nginx.sh`) runs outside meow, so it takes the config lock with `flock -E 75 -w 120 <lock> systemctl reload nginx`:

- A reload that fails under the lock fails the hook.
- When `flock` is not installed, the lock directory is missing, or the lock stays busy for 120s (exit 75), it reloads nginx unlocked: a renewed certificate must not wait for the next reload.
- Any other `flock` error skips the reload and fails the hook with that status.
- It needs util-linux `flock` 2.26 or newer for `-E`.

`meow ssl` always rewrites the hook. The panel helper, on a certificate action, writes the hook when it is missing and replaces it only when it is byte-for-byte the legacy unlocked hook (`#!/bin/sh` plus `systemctl reload nginx`), so a hook the admin edited stays as it is.

## The timezone nginx restart

`system.timezone_set` sets the zone, then schedules the nginx restart that makes nginx's logs follow instead of running it inline: the panel is served through nginx, and an inline restart drops the connection carrying the reply. The helper starts a transient timer (`systemd-run --on-active=3s`, unit `meow-nginx-tz-restart-<id>`) and takes no lock itself (rule A). When it fires, the unit runs `flock -w 120 <config lock> systemctl try-restart nginx`. Unlike the certbot hook it never restarts unlocked when the lock stays busy, because a restart into a half-written config stops nginx; the new zone then waits for the next restart. Without `flock` or the lock directory it restarts unlocked. Each save first stops any still-pending timer (`systemctl stop meow-nginx-tz-restart-*.timer`), so quick repeated saves leave one restart.

## The database network restart

`db.network_set` (the panel's Remote access switch) rewrites the database server's network option file (`db.NetworkFile`: `99-lemp-network.cnf` or `zz-lemp-network.cnf` next to the tuning file) and restarts the database service. Like tune's database restart it runs under the config lock: both go through `db.ApplyConfig`, which takes the lock around the snapshot, the write, the restart and the check of the live server (`@@bind_address` here, the buffer pool size for tune), and keeps it through the rollback restart when the server does not take the change. That rollback restart is where rule C applies to database config: it runs with `context.WithoutCancel`, so it keeps the lock token and outlives a cancelled request, bounded by `db.RollbackRestartTimeout` (120s) so a server that hangs on start cannot hold the lock forever. It holds `mu` and takes no site lock (it changes no one site), with its own 150s deadline (`DBRestartTimeout`) on the first restart; the rollback restart then gets its own 120s, so a failed change can hold `mu` and the config lock for about 270s, longer than the 3m the panel waits. The restart runs inline: the panel's own data is SQLite behind `dbsocket`, not this server, so restarting it cannot drop the reply the way an nginx restart would. `meow install` writes the same file (local only) through the same function, under the CLI's config lock wait, only when the file is missing.

## The dpkg lock

The dpkg lock is a leaf that apt and dpkg take themselves. Every `apt-get` call passes `-o DPkg::Lock::Timeout=300`, so it waits up to five minutes for another apt, dpkg or unattended-upgrades run instead of failing at once. dnf already waits for the RPM database lock and needs no option.

**Follow-up:** removing a PHP extension package (`internal/core/packages/php_extensions.go`) still runs `dpkg --remove`, which fails at once when the dpkg lock is busy. It is not switched to `apt-get -y remove` because that is not equivalent: `dpkg --remove` refuses when another installed package depends on the target, while `apt-get -y remove` would remove those dependents as well. The `apt-get -s remove` simulation guards this only at the time it runs, so the switch would turn a refusal into a wider removal if the package set changes in between. A fix needs a wait for the lock around the `dpkg` call (for example retrying while `/var/lib/dpkg/lock-frontend` is held) without giving up that refusal.

## Follow-ups (out of scope)

- **a.** The old unlocked renewal hook stays on hosts that never re-run `meow ssl` or a panel certificate action.
- **b.** `RemovePHP` checks and then acts: the packages are removed before the fresh-list recheck, and a concurrent `site add` can slip past the site-usage check.
- **d.** `nginx.file_save` reads the previous file outside the transaction and takes no site lock.
- **e.** Installing phpMyAdmin does not exclude a `site add` on the same domain.
- **f.** `meow panel setup` runs outside the install lock.
- **g.** `dpkg --remove` does not wait for the dpkg lock (see "The dpkg lock").
- **h.** During `meow update` the old helper keeps running without these locks until finalize restarts it, and holders recorded by older binaries show as "unknown".
- **i.** apt older than 1.9.11 ignores `DPkg::Lock::Timeout` and still fails at once on a busy dpkg lock.
- **k.** Behaviour change: the CLI's site and site DB locks used to wait forever and now give up after 2m, naming the holder.

## Considered options

- **One host-wide lock**: simplest, but a long tool or PHP job would block every panel action.
- **Per-process re-entry counter**: lets the helper's concurrent goroutines both enter a critical section.
