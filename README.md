# meow

Set up and manage a LEMP server (nginx, MariaDB/MySQL, PHP-FPM) from one command, with an optional web panel.

> **Status:** the Go rewrite of the bash `meow` is feature-complete (milestones 1-5 of 6 done; milestone 6 live-server verification in progress). All CLI commands and `lemp-panel` are wired to the core Go packages. Plan and details: [docs/GO-MIGRATION.md](docs/GO-MIGRATION.md).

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
Choose an edition:
  1) cli   - meow command-line tool only
  2) full  - meow plus the lemp-panel web UI
```

Press Enter or type `1` for the CLI, or type `2` for the full edition. Without a terminal (CI, cloud-init) and without `MEOW_EDITION`, it installs the CLI edition.

The installer downloads the release tarball for your architecture, verifies its `.sha256`, installs the binaries into `/usr/local/bin`, then runs `meow` with any arguments you pass:

```sh
curl -fsSL https://raw.githubusercontent.com/wuyscc/lemp/main/install.sh | sudo sh -s -- version
```

If the checksum does not match, nothing is installed.

### Set up the server

Run `sudo meow install` to configure a fresh server. Choose recommended
web stack settings, add the control panel, or pick versions and tuning
yourself. Every profile lets you pick one or more PHP versions and choose the
default for new sites. Advanced PHP selection in the installer and panel
can offer repository-verified older versions, including PHP 5.6 and 7.0–7.3
where available. End-of-support versions require explicit acknowledgement.
Unattended PHP presets and `meow php install VERSION` use
`MEOW_ALLOW_EOL=1` for this opt-in. Use Ctrl+B to revisit a choice and Esc to cancel. The final review
starts on Cancel. Over SSH, the wizard and review use a centered temporary
screen and restore terminal scrollback before setup runs. Use the shortcuts shown in the review to edit PHP,
panel access, or system changes, or press `r` to recheck HTTPS DNS.
A live progress view shows the current core install phase while keeping
completed steps in terminal scrollback. Limited terminals use numbered
and text prompts with plain progress output.
Use `sudo meow install --dry-run` to preview setup.

The wizard offers to upgrade installed OS packages before adding stack
packages. It defaults to Skip. To opt in from a script, pass
`sudo meow install --upgrade-packages` with your usual unattended presets.
Upgrades may restart services or leave a reboot pending.

Run `meow tui` over an interactive terminal for a read-only service
dashboard. Press `r` to refresh or `q` to quit. For scripts, use
`meow status --json`.

Install optional apps later with `sudo meow install --extras-only`, or opt in
explicitly during setup with `MEOW_EXTRAS`.

Panel setup asks for an admin username and lets you set or generate the
password. A generated password is shown once on the terminal. Unattended
setup reports the path to a root-only credential file. To reset a panel
account from SSH, run `sudo meow panel reset-password --user admin`, replacing
`admin` with the account name.

HTTPS setup asks for an ACME contact email, checks DNS before the final
interactive review, and reports automatic renewal status. If issuance fails, fix DNS, make port 80 reachable, and retry with
`sudo meow ssl <domain>`. To explicitly allow public HTTP, use the setup choice,
`sudo meow panel install --domain <domain> --http`, or `MEOW_PANEL_HTTP=1`.
Public HTTP transmits passwords and session cookies unencrypted and disables
browser passkeys.

If setup stops after the core environment is saved, the installer shows
`sudo meow install --resume` when it can verify the saved checkpoint. Resume
continues core setup from that point. If you need to install an extra afterward,
use `sudo meow install --extras-only` or the targeted retry command shown on
failure.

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
| `meowlemp` | `meowlemp-linux-{amd64,arm64}.tar.gz` | `meow` and `lemp-panel` (web UI) |

## Progress

| Milestone | State |
|---|---|
| 1. Scaffold: module, CI, two editions, `install.sh` | done |
| 2. Foundations: `ui`, `sys`, `txn`, `state`, encrypted `secrets`, `render` | done |
| 3. Distro and stack base: Debian and RHEL adapters, `versions`, `tune`, nginx, MariaDB/MySQL, PHP, `db` | done |
| 4. Sites and apps: vhosts, `site`, `pma`, `composer`, `wp`, `laravel`, `ssl`, `panel install` | done |
| 5. Commands and integration: `install`, `update`, `verify`, `secret`, `status`; panel uses core packages directly | done |
| 6. Verification and migration from the bash version | in progress (parity tests, smoke test and bash-to-Go migration implemented; live VM verification underway) |

All commands (`install`, `php`, `tune`, `site`, `composer`, `laravel`, `panel`, `pma`, `ssl`, `wp`, `db`, `secret`, `status`, `update`, `verify`, `version`, `versions`) are wired to the Go core packages, and `lemp-panel` calls those core packages directly.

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
