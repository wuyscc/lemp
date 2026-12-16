# meow

## General information

Meow sets up and manages a LEMP server on Linux with nginx, PHP-FPM, and your choice of MariaDB or MySQL. Use the `meow` CLI over SSH, or add the optional web panel to manage the same server from a browser.

`meow --help` lists the available commands. On a configured server, `meow status` shows the stack and service health, and `meow status --json` provides the same information for scripts.

## Installation

### Requirements

- A fresh Linux server running systemd on x86-64 or ARM64.
- Ubuntu 22.04 or later, Debian 11 or later, or Rocky Linux, AlmaLinux, RHEL, or CentOS 8 or later.
- Root access and `curl` to fetch the installer. The bootstrap can install missing archive and checksum tools through the system package manager.

### Guided setup

```sh
curl -fsSL https://raw.githubusercontent.com/wuyscc/lemp/main/install.sh | sudo sh
```

The bootstrap checks the OS and inspects installed packages, services, HTTP and HTTPS listeners, site content, and Meow state before making changes. It stops if it finds an existing web stack or setup state. On an eligible host, it verifies the release archive against its published SHA-256 checksum, installs the binaries into `/usr/local/bin`, and starts Meow.

Choose **CLI + web panel** (the interactive default) or **CLI only**, then choose **Simple** or **Advanced**. Simple uses stable nginx, MariaDB, and the recommended supported PHP version for the host. Advanced lets you choose the nginx track and database engine, install multiple PHP versions, and add optional apps. Installing legacy PHP requires an explicit `y` confirmation. Package upgrades before installation are opt-in. The installer shows the selected edition, stack, system changes, and optional apps before setup starts. Choose **Install now** to confirm, or preview the plan with `sudo meow install --dry-run`.

For a panel installation, point your domain at the server and make ports 80 and 443 reachable for HTTPS. If setup leaves HTTPS pending, fix DNS and run `sudo meow ssl <domain>`. If setup stops with a checkpoint, run `sudo meow install --resume`. You can add optional apps later with `sudo meow install --extras-only`.

If Meow already manages the server, use `sudo meow update`. For older updaters, see [offline updates and state recovery](docs/STATE-RECOVERY.md#bootstrap-an-updater-that-predates---file).

### Unattended and manual installation

Arguments after `sh -s --` go to Meow. For example, to apply the web server profile using its defaults:

```sh
curl -fsSL https://raw.githubusercontent.com/wuyscc/lemp/main/install.sh |
  sudo sh -s -- install --yes --profile web
```

Run `meow install --help` for the full list of flags and matching environment variables. Common options include `--db mariadb|mysql|none`, `--php VERSION`, `--panel-domain DOMAIN`, and `MEOW_EXTRAS=pma,composer,wp,laravel,certbot,panel`. Use `--upgrade-packages` to opt in to a package upgrade. Explicit flags take precedence over their matching environment variables.

The unattended bootstrap defaults to the CLI edition and selects the full edition if it detects an existing panel binary on an eligible host. Set `MEOW_EDITION=cli` or `MEOW_EDITION=full` on the root shell to select an edition. Use `MEOW_REF` to select a release tag or `MEOW_BASE_URL` to point to a mirror.

For manual installation, download the matching archive and its `.sha256` file from [GitHub Releases](https://github.com/wuyscc/lemp/releases). This example installs the CLI on x86-64:

```sh
sha256sum -c meowlemp-cli-linux-amd64.tar.gz.sha256 &&
  tar -xzf meowlemp-cli-linux-amd64.tar.gz &&
  sudo install -m 0755 meow /usr/local/bin/meow &&
  sudo meow install
```

| Edition | Release archive |
| --- | --- |
| CLI (`meow`) | `meowlemp-cli-linux-{amd64,arm64}.tar.gz` |
| Full (`meow` and `meow-panel`) | `meowlemp-linux-{amd64,arm64}.tar.gz` |

## Features

| Area | What you can manage |
| --- | --- |
| Sites and apps | Isolated sites with per-site system accounts and PHP-FPM pools, WordPress and Laravel setup, nginx vhosts and snippets, redirects, certificates, files, and scheduled tasks. |
| PHP and databases | Multiple PHP versions, PHP extensions and settings, MariaDB and MySQL databases, users, and grants. New installs bind the database to loopback. Administrators can configure remote access, slow query logging, and binary logging in the panel. |
| Backups and restores | Scheduled site and database backups, local retention, and encrypted copies to S3-compatible storage or SFTP. The panel keeps local copies when a remote upload is interrupted or unverified. |
| Operations | Service status and control, logs, uptime and certificate monitoring, package update checks, and dedicated output pages for package, PHP, and ClamAV installs and upgrades. |
| Host security | Managed Fail2ban jails, SSH changes with automatic rollback if unconfirmed, optional native nftables management, and report-only ClamAV scans. |
| Panel access | Admin, operator, and viewer roles, two-factor authentication, passkeys over HTTPS, and an audit log. |

Under **Security → Fail2ban**, administrators can enable **Probe monitoring** for Meow-managed public sites. Start in **Report only** to review suspicious requests and possible exposures. **Active blocking** is available for direct connections and serves a static HTTP 403 on Meow web blocks. Sites behind a CDN or reverse proxy use report-only monitoring. Network bans can stop a request before it reaches Nginx.

Optional reputation enrichment uses Spamhaus DROP from [The Spamhaus Project](https://www.spamhaus.org/faqs/do-not-route-or-peer-drop/), DShield data from [SANS Technology Institute, Internet Storm Center](https://isc.sans.edu/feeds_doc.html), [FireHOL Level 1](https://iplists.firehol.org/?ipset=firehol_level1), and the [blocklist.de 48-hour export](https://www.blocklist.de/en/export.html). Reputation corroborates observed probes. Multiple feed matches for an address count as one corroboration. Admins can review findings, dismiss them, unblock clients, and allowlist addresses.

Under **Security → ClamAV**, install the scanner, refresh signatures, or scan managed sites. Results appear in the scan console and report history. Expand a report to load findings for that site. History keeps the latest 100 site reports for up to 30 days.

Site removal keeps the site's files and its associated database by default. Use the panel's delete options or pass `--delete-files` or `--delete-db` explicitly to remove them.

## Release

### Update a server

Run `sudo meow update` to install a Meow release, or use the version menu in the panel. The panel ties approval to the exact release archive and reports when server finalization finishes. If a verified update is interrupted, rerun `sudo meow update` to continue any pending installation. Run `sudo meow update --check-packages` separately to see available OS package upgrades.

For an offline update, copy the release archive and its published checksum to the server. Keep the archive's release filename.

```sh
sudo meow update --file /path/to/meowlemp-cli-linux-amd64.tar.gz --check
sudo meow update --file /path/to/meowlemp-cli-linux-amd64.tar.gz
```

Meow takes a state backup before replacing binaries. Run `sudo meow backup state` to take one on demand. See [offline updates and state recovery](docs/STATE-RECOVERY.md) for checksum options, older updater bootstrapping, and restoring shared state.

### Publish a release

Use [Conventional Commits](AGENTS.md). To publish, run **CI and release** from GitHub Actions on the default branch. The [workflow](.github/workflows/ci.yml) runs the checks, computes the next version with git-cliff, verifies both editions for amd64 and arm64, then pushes the tag and publishes the archives, SHA-256 files, and generated notes. Let the workflow create the tag and notes.

Preview the next version and notes locally:

```sh
git cliff --bumped-version
git cliff --unreleased --strip header
```

## Development

Use Go 1.27.4 or later. For web work and full release builds, use Node.js 22 and pnpm 10, as in CI. Use ShellCheck for the shell checks and Python 3 for the optional pseudo-terminal test.

The CLI and panel entry points are in [`cmd/`](cmd/). Shared stack logic lives in [`internal/core/`](internal/core/), panel HTTP handlers and the privileged helper live in [`internal/panel/`](internal/panel/), and the SvelteKit UI lives in [`web/`](web/).

### Run the panel locally

On a fresh checkout, create a development administrator and start the API and UI:

```sh
go install github.com/air-verse/air@latest
go run ./cmd/meow-panel init-admin -data .dev/data -user admin
make dev
```

Sign in at `http://localhost:5173` using the generated password. Air reloads the Go API on `127.0.0.1:8443`, and Vite proxies `/api` to it. The local setup uses fixture configuration and a SQLite database under `.dev/data`. Use a test server for features that require the privileged helper. See the [Linux VM checklist](docs/VM-TEST.md).

### Check and build

```sh
go vet ./...
go test ./...
go run honnef.co/go/tools/cmd/staticcheck@latest ./...
make depguard
shellcheck install.sh tests/*.sh .github/scripts/*.sh
sh tests/install_test.sh
bash tests/release_workflow_test.sh
(cd web && pnpm install --frozen-lockfile && pnpm check && pnpm test)
```

Run `python3 tests/installer_pty.py` for optional interactive installer coverage. Run `make release-cli` or `make release-full` to build one edition locally, or `make release` to build both. The archives and checksum files are written to `dist/`.
