# meow

Set up and manage a LEMP server (nginx, MariaDB/MySQL, PHP-FPM) from one command, with an optional web panel.

> **Status:** the Go rewrite is in progress (milestone 1, scaffold). The installer and release pipeline work, but `meow` only implements `version` and `help` so far. The other commands are being ported from the bash version. See [docs/GO-MIGRATION.md](docs/GO-MIGRATION.md).

## Editions

| Edition | Release asset | Installs |
|---|---|---|
| `meowlemp-cli` | `meowlemp-cli-linux-{amd64,arm64}.tar.gz` | `meow` |
| `meowlemp` | `meowlemp-linux-{amd64,arm64}.tar.gz` | `meow` and `lemp-panel` (web UI) |

## Requirements

- Linux on `x86_64` or `aarch64`
- root (`sudo`)
- `curl`
- `sha256sum` or `shasum`

## Install

```sh
curl -fsSL https://gitlab.com/meow-lemp/meow/-/raw/main/install.sh | sudo sh
```

On a terminal, the script asks which edition to install:

```
Choose an edition:
  1) cli   - meow command-line tool only
  2) full  - meow plus the lemp-panel web UI
```

Press Enter or type `1` for the CLI, or type `2` for the full edition. Without a terminal (CI, cloud-init) and without `MEOW_EDITION`, it installs the CLI edition.

The installer downloads the release tarball for your architecture, verifies its `.sha256`, installs the binaries into `/usr/local/bin`, then runs `meow` with any arguments you pass:

```sh
curl -fsSL https://gitlab.com/meow-lemp/meow/-/raw/main/install.sh | sudo sh -s -- version
```

If the checksum does not match, nothing is installed.

### Non-interactive

```sh
curl -fsSL https://gitlab.com/meow-lemp/meow/-/raw/main/install.sh | sudo MEOW_EDITION=full sh
```

| Variable | Meaning |
|---|---|
| `MEOW_EDITION` | `cli` or `full`. Skips the prompt. Any other value is an error. |
| `MEOW_REF` | Release tag to install. Default: latest. |
| `MEOW_BASE_URL` | Download base URL. Default: the GitLab release assets. |

### Manual install

Download the tarball and its `.sha256` from the [releases page](https://gitlab.com/meow-lemp/meow/-/releases), then:

```sh
sha256sum -c meowlemp-cli-linux-amd64.tar.gz.sha256
tar -xzf meowlemp-cli-linux-amd64.tar.gz
sudo install -m 0755 meow /usr/local/bin/meow
```

Check it works:

```sh
meow version
```

## Build from source

Needs Go 1.27.4 or newer. The full edition also needs Node and pnpm for the web UI.

```sh
make release-cli      # dist/meowlemp-cli-linux-*.tar.gz
make release-full     # dist/meowlemp-linux-*.tar.gz (builds web/ first)
make release          # both
make VERSION=v0.1.0 release
```

## Develop

```sh
go test ./...
make depguard                  # cmd/meow must not pull in panel-only dependencies
sh tests/install_test.sh
sh tests/release_test.sh
```
