# meow

Set up and manage a LEMP server (nginx, MariaDB/MySQL, PHP-FPM) from one command, with an optional web panel.

> **Status:** the Go rewrite of the bash `meow` is feature-complete (milestones 1-5 of 6 done; milestone 6 live-server verification in progress). All CLI commands and `meow-panel` are wired to the core Go packages. Plan and details: [docs/GO-MIGRATION.md](docs/GO-MIGRATION.md).

## Requirements

- Linux on `x86_64` or `aarch64`
- root (`sudo`)
- `curl`
- `sha256sum` or `shasum`

## Install

For an existing host with an older updater, follow the verified bootstrap steps before its first shared-state update. [Offline updates and state recovery](docs/STATE-RECOVERY.md#bootstrap-an-updater-that-predates---file)

```sh
curl -fsSL https://raw.githubusercontent.com/wuyscc/lemp/main/install.sh | sudo sh
```

Fresh installs download the CLI edition. Reruns detect an existing panel binary
and download the full edition. Set `MEOW_EDITION=cli` or `MEOW_EDITION=full` to
override detection. You can choose to add the panel during server setup.

The installer downloads the release tarball for your architecture, verifies its `.sha256`, installs the binaries into `/usr/local/bin`, then runs `meow` with any arguments you pass:

```sh
curl -fsSL https://raw.githubusercontent.com/wuyscc/lemp/main/install.sh | sudo sh -s -- version
```

If the checksum does not match, nothing is installed.

### Set up the server

Run `sudo meow install` to configure a fresh server. Choose **Web server**,
**Web server + control panel**, or **Custom setup**. The guided choices use
stable nginx, MariaDB, and the recommended supported PHP version for the host.
Custom setup and **Edit PHP** let you install multiple PHP versions and choose
the default for new sites. Advanced PHP selection offers repository-verified
legacy versions where available and requires explicit acknowledgement.
Unattended PHP presets and `meow php install VERSION` use `MEOW_ALLOW_EOL=1`
for this opt-in.

Setup uses numbered choices and leaves the transcript in scrollback. At review,
choose **Install**, **Cancel**, or a section to edit. Enter selects **Cancel**
by default. Press Ctrl+C to stop setup or run `sudo meow install --dry-run`
to preview changes.

Custom setup and **Edit stack settings** offer OS package upgrades before stack
installation. The default is Skip. Pass `--upgrade-packages` to opt in from a
script. Upgrades may restart services or leave a reboot pending.

A new install makes the database server listen on 127.0.0.1 only (and turns
MySQL's X Protocol off), which is all sites on the same server need. Servers
installed earlier keep their settings on update: MySQL and EL MariaDB listen on
every interface by default, so the panel's **Databases** page warns when the
server accepts connections from other hosts and offers **Restrict to this
server only**. An admin can turn **Remote access** on there; other hosts then
also need a database user whose allowed host is not `localhost`, and a
firewall rule for the port, which meow never opens.

Run `meow status` for a text report or `meow status --json` for scripts.
The compatibility command `meow tui` prints a read-only text report.

Release checks appear next to the installed version in the panel header.
If a verified release update stops during binary installation or server
finalization, rerun `sudo meow update` to finish the pending release.
Run `sudo meow update --check-packages` or expand **LEMP package updates** on the
dashboard to refresh repository metadata and see candidate package versions.
The daily check reports candidates without installing them.

### Offline updates and state backups

Transfer the release archive for your installed edition and architecture with
its published `.sha256` file. Keep the release filename, then run:

```sh
sudo meow update --file /path/to/meowlemp-cli-linux-amd64.tar.gz --check
sudo meow update --file /path/to/meowlemp-cli-linux-amd64.tar.gz
sudo meow backup state
```

Use `--dry-run` to verify and preview the update, or `--checksum-file PATH`
when the sidecar is elsewhere. Both editions take a state backup before
replacing binaries and keep the last seven daily backups. See
[offline bootstrapping and state recovery](docs/STATE-RECOVERY.md) for older
updaters, migration, and restoring the shared SQLite database.

### Manage sites and IP bans

Site removal keeps the folder by default. To permanently delete the site's
folder at `/meow/<domain>/`, select the folder checkbox in the panel's delete
dialog or pass `--delete-files`. Site removal also keeps the database and
database user created with the site unless you select the database checkbox
or pass `--delete-db`; they are dropped after the site is removed, and if the
drop fails the site stays removed and the database or user may remain, and the Databases page may list a database that no longer exists until you select Refresh.
Other databases and backups are always kept.

```sh
sudo meow site remove example.com --delete-files
sudo meow site remove example.com --delete-db
sudo meow site add example.com --db --db-name shop --db-user shop_app
sudo meow security fail2ban status
sudo meow security fail2ban ban sshd 192.0.2.10
sudo meow security fail2ban unban sshd 192.0.2.10
```

Leave site account and database names empty to generate them. The WordPress
and Laravel installers accept the same database name options when creating a
database. In the panel, the PHP site form can create a database and shows the
generated password after creation. Use **Security → Overview** to manage
Fail2ban bans. Manual bans use the selected jail's configured duration.

Run `sudo meow security harden` to install or refresh the managed jails. The
Nginx jails read both the global access log and the JSON access logs of managed
sites. The probe jail counts repeated requests for sensitive paths, including
requests redirected to HTTPS. Review active bans and unban addresses in
**Security → Fail2ban**.

On hosts behind a CDN or reverse proxy, apply client bans at the edge. Keep
trusted proxy addresses or CIDRs in `ignoreip` for the origin's Nginx jails
via a Fail2ban `jail.d/*.local` override. Origin firewall bans operate on peer
addresses, and arbitrary forwarding headers are unsuitable for ban decisions.
Use the same local override to set `port` for sites served on custom ports.

Use **Settings → Database** for remote access, the slow query log, and binary
logging. Slow query thresholds and retention can be applied while the database
is running. Turning binary logging on or off restarts the database. Use
**Settings → Nginx** to edit site and snippet configurations.

Backup jobs can save locally or send encrypted archives to an S3 or SFTP
target. Both count and age limits apply after each successful backup. The
Jobs tab shows when rotation last ran and whether cleanup needs a retry.
The Runs tab shows which copies are available to restore.

### Host security settings

Use **Settings → SSH** to stage an SSH port or authentication change. For
firewalls managed elsewhere, allow the new SSH port there before staging.
Use a second connection to test access. Confirm within five minutes to keep
the change. An unconfirmed change reverts automatically.

Use **Security → Firewall** to preview a native nftables policy, or run
`sudo meow security harden --firewall nftables --allow-tcp 8443` when 8443 is
the direct panel port. Include any other ports that need inbound access.
Native mode is for hosts where Meow can be the sole host firewall manager.
Use **Security → Fail2ban** to select proxy mode for web traffic delivered
through a CDN or reverse proxy and manage client bans at the edge.

Use **Security → ClamAV** to install the scanner, refresh signatures, and
scan managed sites. The official Talos database is the default. InterServer
and Linux Malware Detect are optional, unsigned third-party sources. Results
are report-only. Schedule daily scans when you are ready to use them. Saving an
existing schedule updates it to record daily job outcomes in the panel.

### Optional apps and panel setup

Choose optional apps in Custom setup, with `MEOW_EXTRAS`, or later with
`sudo meow install --extras-only`.

Panel setup asks for an admin username and lets you set or generate the
password. A generated password is shown once on the terminal and must be
changed at first sign-in. Unattended setup reports the path to a root-only
credential file. To reset a panel
account from SSH, run `sudo meow panel reset-password --user admin`, replacing
`admin` with the account name.

On an interactive terminal, HTTPS setup checks DNS after you choose a domain
and HTTPS, before asking for credentials. If DNS needs attention, you can edit
the domain, recheck DNS, or continue with HTTPS pending. The panel stays
inaccessible over public HTTP while HTTPS is pending. Fix DNS, make port 80
reachable, and run `sudo meow ssl <domain>` to finish. To explicitly allow public HTTP, use the setup choice,
`sudo meow panel install --domain <domain> --http`, or `MEOW_PANEL_HTTP=1`.
Public HTTP transmits passwords and session cookies unencrypted and disables
browser passkeys.

If setup stops, the summary shows completed work, where it stopped, the next
step, and the install log. A verified checkpoint offers
`sudo meow install --resume` to finish core setup. If an extra fails after
core setup, fix the reported issue and run `sudo meow install --resume`; it
installs the optional apps that are still pending, starting with the one that
failed.

### Non-interactive

```sh
curl -fsSL https://raw.githubusercontent.com/wuyscc/lemp/main/install.sh | sudo MEOW_EDITION=full sh
```

| Variable | Meaning |
|---|---|
| `MEOW_EDITION` | `cli` or `full`. Overrides automatic edition selection. Any other value is an error. |
| `MEOW_REF` | Release tag to install. Default: latest. |
| `MEOW_BASE_URL` | Download base URL. Default: the GitHub release assets. |

Arguments after `sh -s --` go to `meow`, so the installer can also run an
unattended setup:

```sh
curl -fsSL https://raw.githubusercontent.com/wuyscc/lemp/main/install.sh | sudo sh -s -- install --yes --profile web --php 8.3
```

`meow install` takes each choice as a flag or as the matching variable. A flag
that is set wins over its variable.

| Flag | Variable | Meaning |
|---|---|---|
| `--yes` | `MEOW_YES=1` | Accept the default answer to every question. |
| `--profile` | `MEOW_INSTALL_PROFILE` | `web`, `panel` or `custom`. |
| `--db` | `MEOW_DB_ENGINE` | `mariadb`, `mysql` or `none`. |
| `--php` | `MEOW_PHP_VERSION` | PHP version to install, such as `8.3`. |
| | `MEOW_EXTRAS` | Comma-separated optional apps: `pma`, `composer`, `wp`, `laravel`, `certbot`, `panel`. |
| `--panel-domain` | `MEOW_PANEL_DOMAIN` | Domain for the control panel. |

`--profile`, `--db` and `--php` apply only to a fresh install, not to
`--resume` or `--extras-only`.

### Manual install

Download the tarball and its `.sha256` from the [releases page](https://github.com/wuyscc/lemp/releases), then:

```sh
sha256sum -c meowlemp-cli-linux-amd64.tar.gz.sha256
tar -xzf meowlemp-cli-linux-amd64.tar.gz
sudo install -m 0755 meow /usr/local/bin/meow
```

Check it works:

```sh
meow version
```

## Editions

| Edition | Release asset | Installs |
|---|---|---|
| `meowlemp-cli` | `meowlemp-cli-linux-{amd64,arm64}.tar.gz` | `meow` |
| `meowlemp` | `meowlemp-linux-{amd64,arm64}.tar.gz` | `meow` and `meow-panel` (web UI) |

## Progress

| Milestone | State |
|---|---|
| 1. Scaffold: module, CI, two editions, `install.sh` | done |
| 2. Foundations: `ui`, `sys`, `txn`, `state`, encrypted `secrets`, `render` | done |
| 3. Distro and stack base: Debian and RHEL adapters, `versions`, `tune`, nginx, MariaDB/MySQL, PHP, `db` | done |
| 4. Sites and apps: vhosts, `site`, `pma`, `composer`, `wp`, `laravel`, `ssl`, `panel install` | done |
| 5. Commands and integration: `install`, `update`, `verify`, `secret`, `status`; panel uses core packages directly | done |
| 6. Verification and migration from the bash version | in progress (parity tests, smoke test and bash-to-Go migration implemented; live VM verification underway) |

All commands (`install`, `php`, `tune`, `site`, `composer`, `laravel`, `panel`, `pma`, `ssl`, `wp`, `db`, `secret`, `status`, `update`, `verify`, `version`, `versions`) are wired to the Go core packages, and `meow-panel` calls those core packages directly.

## Build from source

Clone with `git clone git@github.com:wuyscc/lemp.git`.

Needs Go 1.27.4 or newer. The full edition also needs Node and pnpm for the web UI.

```sh
make release-cli      # dist/meowlemp-cli-linux-*.tar.gz
make release-full     # dist/meowlemp-linux-*.tar.gz (builds web/ first)
make release          # both
make VERSION=v0.1.0 release
```

## Release

Commits follow [Conventional Commits](https://www.conventionalcommits.org) (rules in [AGENTS.md](AGENTS.md)). Pushing a tag `vX.Y.Z` builds and publishes the release, with notes generated by [git-cliff](https://git-cliff.org) from `cliff.toml`.

To cut a release, open **Actions → CI and release → Run workflow**, then select the default branch. The workflow computes the version, runs the checks, and publishes the tag and release assets using the built-in GitHub token. Locally, `git cliff --bumped-version` shows the next version and `git cliff --unreleased` its notes.

## Develop

```sh
go test ./...
make depguard                  # cmd/meow must not pull in panel-only dependencies
sh tests/install_test.sh
# Optional pseudo-terminal coverage (Unix with Python 3)
python3 tests/installer_pty.py
sh tests/release_test.sh
```
