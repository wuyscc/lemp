# meow

Set up and manage a LEMP server (nginx, MariaDB/MySQL, PHP-FPM) from one command, with an optional web panel.

> **Status:** the Go rewrite of the bash `meow` is feature-complete (milestones 1-5 of 6 done; milestone 6 live-server verification in progress). All CLI commands and `meow-panel` are wired to the core Go packages. Plan and details: [docs/GO-MIGRATION.md](docs/GO-MIGRATION.md).

## Requirements

- Linux on `x86_64` or `aarch64`
- root (`sudo`)
- `curl`
- `sha256sum` or `shasum`

## Install

If your installed version still uses GitLab for updates, run the GitHub installer below and select your current edition to switch to GitHub releases.

```sh
curl -fsSL https://raw.githubusercontent.com/wuyscc/lemp/main/install.sh | sudo sh
```

On a terminal, use Up or Down and Enter to choose an edition. With plain-text input, the script shows this numbered menu:

```
Choose what to download
Server setup comes after this download.
You can add the panel during server setup.
  1) Command line only (cli)
  2) Command line + control panel (full)
```

Press Enter or type `1` for the CLI, or type `2` for the full edition. Without a terminal (CI, cloud-init) and without `MEOW_EDITION`, it installs the CLI edition.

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

The review starts on Cancel. Open **Change settings** to edit the plan, or use
the shortcuts shown in the wizard. The review keeps Install and Cancel visible
as you page through details. Ctrl+B returns to the previous question and Esc
cancels. Use `sudo meow install --dry-run` to preview changes.

The wizard restores terminal scrollback before setup runs. The live view shows
the current operation, elapsed time, last completed milestone, and next planned
step when known. Press Ctrl+C to stop and wait for setup to finish stopping.
Limited terminals use numbered and text prompts with plain progress output.

Custom setup and **Edit stack settings** offer OS package upgrades before stack
installation. The default is Skip. Pass `--upgrade-packages` to opt in from a
script. Upgrades may restart services or leave a reboot pending.

Run `meow tui` over an interactive terminal for a read-only service
dashboard. Press `r` to refresh or `q` to quit. For scripts, use
`meow status --json`.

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
core setup, the summary shows a targeted retry command for that extra.

### Non-interactive

```sh
curl -fsSL https://raw.githubusercontent.com/wuyscc/lemp/main/install.sh | sudo MEOW_EDITION=full sh
```

| Variable | Meaning |
|---|---|
| `MEOW_EDITION` | `cli` or `full`. Skips the prompt. Any other value is an error. |
| `MEOW_REF` | Release tag to install. Default: latest. |
| `MEOW_BASE_URL` | Download base URL. Default: the GitHub release assets. |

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
