# Per-site users, PHP pools and folders

## Context

One hacked site should not reach the others. Today this is only half done:

- **CLI sites** (`meow site add`) get a `site_<domain>` user and pool, but files are group `nginx`.
- **Panel sites** run PHP as `nginx`, which can read every site.
- **Bugs found by reading the code** (not run):
  - `meow site fix` resets CLI sites to `root:nginx`, which the site user can't read.
  - `a-b.com` and `a.b.com` get the same user.
  - Importing and saving a CLI site leaves two pools named `[domain]`.
  - The panel helper's sandbox cannot run `useradd`.

**Does a separate user need a separate pool?** Yes. PHP-FPM workers run as their pool's user. One FPM service per PHP version still holds all the pools.

## Decisions

- Folder is `/meow/<domain>/`, keyed by domain, so renaming the user moves no files. *(your choice)*
- One user per site. Existing sites keep working and are migrated one at a time. Extras come later. *(my defaults, change if wrong)*

## The key idea: nginx gets its own user

Removing `nginx:nginx` from sites is not enough while nginx and old PHP share the `nginx` identity.

- nginx workers run as a new user, `meow-web`, which is also in group `nginx` so old sites keep working.
- **No PHP ever runs as `meow-web`.** Only it may read site files and connect to site sockets.

| Path under `/meow` | owner:group | mode | Holds |
|---|---|---|---|
| `/meow`, `/meow/<d>` | root:root | 0711 | |
| `<d>/public_html` | user:meow-web | 2750 (files 0640) | code, uploads |
| `<d>/conf.d` | root:user | 0750 | custom nginx and PHP settings |
| `<d>/logs/nginx` | root:meow-web | 0750 | access and error logs |
| `<d>/logs/php` | user:user | 0750 | PHP errors |
| `<d>/tmp`, `<d>/sessions` | user | 0700 / 2700 | uploads in progress, sessions |
| FPM socket | user:meow-web | 0660 | |

Also needed for the isolation to be real:

- nginx `disable_symlinks if_not_owner`, so a site cannot symlink to another site's files.
- `opcache.validate_permission=1` and `validate_root=1`, because pools share one OPcache.
- Per-pool `open_basedir`, session, temp and error log paths, with no shared `/tmp`.
- `pm = ondemand`, so idle memory does not grow with the number of sites.
- `conf.d` is root-owned. PHP settings from it pass a key allowlist and are never included raw.

## Names

- **Username:** `s_<domain with _>`. If longer than 32 or taken: `s_<first 23>_<6 hex of sha256>`.
- **User-chosen:** `^[a-z][a-z0-9_-]{2,31}$`, not existing or reserved. System account, no shell.
- **Socket:** `meow-<8 hex site id>-<php>.sock`. It does not contain the domain or user, so renames don't touch it and the 57-character domain limit goes away for new sites.
- **Pool file:** `meow-<domain>.conf`, the same for CLI and panel.

## Source of truth

`/etc/meow-lemp/sites.json` (root, 0600, locked, atomic writes): domain, id, user, uid, gid, state. One resolver returns a site's paths and user, and falls back to `<sites_root>/<domain>` plus `nginx` for sites not listed. The helper never takes paths or users from the panel. The panel DB only caches them for display.

## Phases (each ships and is testable alone)

**0. Fix today's bugs and add the resolver.** No behaviour change otherwise.
- Fix the four bugs above (the sandbox one lands in phase 2).
- Route every `<sites_root>/<domain>` join through the resolver.
- Files: `internal/core/stack/site/{manage,vhost,site,pool}.go`, `internal/panel/helper/{sites,files}.go`, `helper/rpc/cron.go`, `internal/panel/server/{sites,cron}.go`.

**1. Core and CLI**, behind `meow site add --isolated [--user X]`.
- `meow isolation enable` sets up the host once (`meow-web`, nginx.conf, SELinux), is reversible, and first warns about old symlinks it would break.
- Create user and folders before installing apps. Run wp-cli, Composer and unpacking as the site user (add a run-as field to `sys.Cmd`).
- Pass the WordPress admin password on stdin, not as a command argument others can see.
- Per-site cron, logrotate and fail2ban log paths. `fix`, `remove` and `list` use the resolver.
- On remove, hand kept files back to root so a reused user ID cannot read them.
- Files: `core/stack/{site,wp,composer,laravel}`, `core/sys/{sys,users}.go`, `core/distro/rhel.go`, `core/stack/security.go`, `templates/vhost-*.conf`.

**2. Helper and panel.**
- Helper unit: allow `/meow` and `/etc/logrotate.d`; run `useradd`, `usermod`, `userdel`, `semanage` via `systemd-run`.
- Make `core/update/migrate.go` reliably re-render units on update.
- File manager, backup, restore, cron, logs, certificates and import use the resolver. They jail to `public_html`, create files as the site user, and never follow symlinks as root.
- Certificates use a root-owned ACME webroot.
- UI: username field with a suggested default, and an "Isolated" badge.

**3. Make isolation the default.** Update `docs/INIT-CONTRACT.md`, `docs/GO-MIGRATION.md`, `GLOSSARY.md`, goldens and `tests/parity`.

**4. Rename a site's user** (CLI and panel): brief 503, stop pool and cron, `usermod` and `groupmod`, re-render.

**5. Migrate existing sites:** `meow site isolate <domain>` with `--rollback` and `--finalize`, plus a panel button.
1. Check for custom roots, hardcoded paths, crons and disk space; record the HTTP status.
2. Snapshot vhost, pools, cron, certbot renewal, and every file's owner and mode.
3. Create user and folders, serve 503, stop the old pool and cron.
4. Move files into `public_html`; edit the vhost in place so hand edits survive.
5. Update pool, cron, logrotate and certbot paths; leave a symlink at the old path.
6. Test configs and compare the HTTP status. Any failure rolls back automatically.

## Risks

- Enabling isolation changes nginx's user once for the whole server, including old sites.
- **Old sites stay exposed until migrated** (panel ones are world-readable). The UI must say so.
- Site users own their code, so a hacked site can rewrite itself. Today code is root-owned. A "lock code" switch can restore that later.
- Group inheritance on `public_html` can be lost by `mv` or `chmod`, giving 403s. `site fix` repairs it. WordPress updates need testing.
- One broken pool stops every site on that PHP version, so each change must pass `php-fpm -t` first.
- Some items rest on Linux behaviour not yet proven here: `disable_symlinks`, the OPcache flags, `useradd` under the sandbox, SELinux labels.

## Verification

- **Unit tests (macOS):** naming and collisions, registry, resolver fallback, command order, failures injected at each migration step, old output unchanged.
- **Containers** (`tests/real/run.sh`, new `isolation` target): two isolated sites and one old one. From one site, reading another's files, sessions or logs, using its socket, including its code, or fetching a symlink to it must all fail. Static files, uploads, sessions, phpMyAdmin and the old site must still work.
- **VMs** (Ubuntu, Rocky with SELinux enforcing; add to `docs/VM-TEST.md`): create and rename from the panel, cron, certificate renew dry run, logrotate, WordPress update, Laravel, migrate then roll back, reboot, upgrade from the previous release.

## Further ideas (not in this plan)

1. **`meow doctor` isolation check**, so drift is caught. I would do this first.
2. **SFTP per site** with keys, locked to the site folder.
3. **Resource limits:** a server-wide PHP worker budget, disk quota, per-site systemd slice.
4. **No PHP in upload folders**, and per-site `disable_functions`.
5. **One database user per site**, if any share one today.
6. **A separate FPM service per site** for high-risk sites: stronger sandbox, more memory.
7. **Hide other users' processes** (`hidepid`).

## Before starting

Commit the current frontend work, then start with phase 0 on its own branch.
