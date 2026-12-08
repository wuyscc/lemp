# Every site isolated: CLI and panel

Builds on 2026-12-08-site-isolation-design.md (phase 1 is merged). Replaces its phases 2, 3 and 5.

## Intent

Isolation is not a feature to switch on. Every site, from the CLI or the panel, gets its own user, PHP pool and `/meow/<domain>/`. There are no users yet, so the old mode is deleted, not migrated.

## Decided

- Panel support and the new default land together.
- The old non-isolated mode is removed.
- phpMyAdmin moves to its own domain.

## What changes for the person using it

- `meow install` prepares the server (nginx runs as `meow-web`). `meow isolation enable|disable` go away; `status` stays.
- `meow site add`, `wp install`, `laravel new` always isolate. `--isolated`, `--root`, `--pma` and `meow site root` go away; `--user` stays.
- Panel: add-site form has a username field with a suggested default; the site page shows user and folder.
- Panel "import" lists only sites made by the CLI and not yet in the panel.
- `meow pma install --domain db.example.com` (and the same in panel Tools) makes a dedicated vhost. `pma attach` goes away.
- No upgrade path from an earlier install: reinstall.

## How (builder's calls)

- One registry, one path layout, one pool name (`meow-<domain>.conf`) for CLI and panel.
- The helper stays sandboxed. Creating and deleting an account (with the cleanup of that user's cron, at jobs and temp files) runs as a transient unit through `systemd-run --wait --pipe`; the helper unit gains write access only to `/meow`, `/etc/logrotate.d` and `/var/lib/meow-lemp/acme`.
- The helper takes only a domain and an optional username; paths and ids come from the registry.
- File manager and backups are jailed to `public_html`. The backup archive format is unchanged.
- Panel cron runs as the site user with the site's PHP version.
- Panel log viewer and monitoring read `/meow/<domain>/logs/`.
- Panel certificates use one root-owned ACME webroot.
- Deleted: `site_*` users and their phase 0 handling, the shared `/var/www` layout, `sites_root`, installer-vhost adoption.

## Non-goals

Renaming a site's user, SFTP, resource limits, migrating old sites.

## Anti-goals

- Loosening the helper sandbox to make `useradd` work.
- A panel action that works only on some sites.

## Order of work (one plan each)

1. Panel and helper handle isolated sites.
2. Make it the only mode: installer, CLI, panel; delete the old code.
3. phpMyAdmin on its own domain.

## Proof needed

Unit tests on Linux as well as macOS; the container isolation check extended to panel-created sites; a systemd container (or VM) showing the sandboxed helper can create and remove a site. Rocky with SELinux still needs a real VM.
