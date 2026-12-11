# Named host locks with a fixed lock order

The root CLI `meow`, the panel's root helper `meow-helper` and `meow update` all change the same nginx/PHP configuration, state files, sites and databases, but they shared no lock. So we use targeted, named flock locks from `internal/core/hostlock` instead of one host-wide lock, so the panel stays usable during long jobs. Each lock records its holder (`{pid, op, since}`) so a busy error can name the process and the operation that holds it.

## Decisions

- **Lock files live in `/var/lib/lemp/locks/`** (dir 0700, files 0600). That directory is inside the helper's `StateDirectory=lemp`, so it persists. `/run/lemp` is removed when the helper stops, and `/run/lock` is world-writable, so neither is used.
- **Re-entry is tracked through the ctx, not the process.** The helper runs RPCs and jobs on separate goroutines, so a process-wide counter would let both into the critical section. Every acquisition opens its own fd, so flock excludes sibling ctxs even within one process. Acquiring a lock the ctx already carries is a no-op.
- **The lock order is checked at runtime.** Acquiring a lock ranked at or below one the ctx already holds returns `ErrLockOrder`. This also forbids holding two site locks at once.
- **Errors name the holder.** For example: `the nginx/PHP configuration is locked by "meow site add example.com" (pid 123, running 40s); gave up after 2m0s`. A dead or unreadable holder shows as "an unknown process", and a holder in this same process as "held by this process". Fail-fast locks keep their existing message prefixes, such as "another stack installation is in progress".
- **Op labels never carry the full argv**, which can hold secrets. The CLI records its command path plus the first argument only when that argument is a valid domain. Helper RPCs record `panel: <action> <domain>` and helper jobs `panel job <tool> <target>`.

## Lock order

Take locks only in this order, lowest first, and hold at most one site lock:

1. **Install lock**: flock on the `/etc/meow-lemp` dir, fail fast.
2. **Release install lock**: flock on the bin dir, fail fast.
3. **Site lifecycle lock**: `/var/lib/lemp/site-locks/<domain>`.
4. **Helper `Server.mu`**: a marker in the ctx only.
5. **Site account lock** (taken by a subprocess).
6. **Cron dir lock**: `/etc/cron.d`.
7. **Config lock**: `locks/config.lock`.
8. **Site DB lock**: `<creds>.site-db.lock`.
9. **State lock**: `locks/state.lock`.
10. **Leaves**: secrets store, package cache, hostdb backup dir, statecutover, dpkg.

## Rules

- **A.** A subprocess never takes a lock its parent holds, because the ctx does not cross exec. This applies to `meow isolation account *`, `meow php ext *` and the certbot renew hook.
- **B.** Never run apt or ACME while holding the config lock. The one exception is certbot `--nginx`.
- **C.** `context.WithoutCancel` keeps the lock token; a fresh `context.Background()` inside a locked chain does not.

## Wait times

| Lock | CLI | Helper RPC | Helper job |
|---|---|---|---|
| install | fail fast | n/a | n/a |
| site | 2m | deadline − 5s, taken before `mu` | 2m |
| config | 2m | min(20s, deadline − 5s), under `mu` | 2m |
| site DB | 2m | deadline − 5s | 2m |
| state | 30s | 30s | 30s |

A busy wait in the helper maps to `rpc.CodeBusy`, with the holder named. The CLI prints "Waiting for …" once a wait passes one second.

## The dpkg lock

The dpkg lock is a leaf that apt and dpkg take themselves. Every `apt-get` call passes `-o DPkg::Lock::Timeout=300`, so it waits up to five minutes for another apt, dpkg or unattended-upgrades run instead of failing at once. dnf already waits for the RPM database lock and needs no option.

**Follow-up:** removing a PHP extension package (`internal/core/packages/php_extensions.go`) still runs `dpkg --remove`, which fails at once when the dpkg lock is busy. It is not switched to `apt-get -y remove` because that is not equivalent: `dpkg --remove` refuses when another installed package depends on the target, while `apt-get -y remove` would remove those dependents as well. The `apt-get -s remove` simulation guards this only at the time it runs, so the switch would turn a refusal into a wider removal if the package set changes in between. A fix needs a wait for the lock around the `dpkg` call (for example retrying while `/var/lib/dpkg/lock-frontend` is held) without giving up that refusal.

## Considered options

- **One host-wide lock**: simplest, but a long tool or PHP job would block every panel action.
- **Per-process re-entry counter**: lets the helper's concurrent goroutines both enter a critical section.
