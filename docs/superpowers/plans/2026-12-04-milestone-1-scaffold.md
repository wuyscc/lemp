# Milestone 1: Scaffold Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add the `cmd/meow` entry point, a guard that keeps panel-only dependencies out of it, release builds for both editions and both arches, the edition-choosing `install.sh`, and CI.

**Architecture:** `cmd/meow/main.go` is a thin shell over `internal/cli.Run(args, stdout, stderr, env) int`, which is testable without a process. Real commands arrive in later milestones. Release and install are scripts and Makefile targets verified by shell tests that need no network or root.

**Tech Stack:** Go 1.27.4, POSIX sh, GNU make, GitLab CI. `shellcheck` and `staticcheck` run only in CI (not installed locally).

**Spec:** `docs/GO-MIGRATION.md` (sections: Two editions, Milestones 0-1, Verification).

## Global Constraints

- Module is `meow`; `go 1.27.4` in `go.mod`.
- Editions: `meowlemp-cli` (only `meow`) and `meowlemp` (`meow` + `lemp-panel`). Assets: `meowlemp-cli-linux-{amd64,arm64}.tar.gz` and `meowlemp-linux-{amd64,arm64}.tar.gz`, each with a `.sha256` beside it.
- Builds: `CGO_ENABLED=0 GOOS=linux`, `-trimpath -ldflags "-s -w"`.
- `./cmd/meow` must not depend on `github.com/gofiber/fiber`, `modernc.org/sqlite`, `filippo.io/age`, `github.com/minio/minio-go`, `github.com/pkg/sftp`.
- `install.sh`: POSIX sh, about 40 lines, installs to `/usr/local/bin`, then `exec meow "$@"`. `MEOW_BASE_URL` and `MEOW_REF` keep working. `MEOW_EDITION=cli|full` skips the edition prompt. With a TTY it asks (read from `/dev/tty`). With no TTY and no `MEOW_EDITION` it installs `cli`.
- Download base: `https://gitlab.com/meow-lemp/meow/-/releases/permalink/latest/downloads` (a `MEOW_REF` other than latest uses `.../-/releases/$MEOW_REF/downloads`).
- `meow version` prints `meow <version>` (as bash does: `echo "meow $VERSION"`); `--version` is an alias; `help|-h|--help` prints usage.
- Do not touch `init/` or `panel/` (read-only references).

## Review Focus

- `meow` with an unknown command prints usage to stderr and exits 1 (bash did the same).
- `install.sh` with a tarball whose `.sha256` does not match must exit non-zero and install nothing.
- `install.sh` with an unsupported arch (e.g. `armv7l`) exits non-zero with a clear message.
- `install.sh` with `MEOW_EDITION=bogus` exits non-zero.
- `install.sh` must not leave the old binary half-replaced: install via temp file then `mv`.

---

### Task 1: `cmd/meow` entry point and `internal/cli`

**Files:**
- Create: `cmd/meow/main.go`, `internal/cli/cli.go`, `internal/cli/cli_test.go`

**Interfaces:**
- Produces: `func Run(args []string, stdout, stderr io.Writer) int` in package `cli` (`args` excludes the program name); `var Version = "dev"` in package `cli`, set at build time with `-ldflags "-X meow/internal/cli.Version=..."`.

- [ ] **Step 1: Write failing tests** in `internal/cli/cli_test.go`: `TestVersion` (`Run([]string{"version"}, ...)` and `"--version"` return 0 and print `"meow dev\n"`); `TestHelp` (`help`, `-h`, `--help`, and no args each return 0 and stdout contains `"Usage:"`); `TestUnknownCommand` (`Run([]string{"bogus"}, ...)` returns 1, stdout empty, stderr contains `"Usage:"`).
- [ ] **Step 2:** Run `go test ./internal/cli/` and expect a compile failure (`Run` undefined).
- [ ] **Step 3:** Implement `Run` in `internal/cli/cli.go` with a `switch` on `args[0]`; the usage text lists the command names from `init/meow` `usage()` (read it) with a trailing line "(not yet implemented in this build)" for every command except `version` and `help`. Implement `cmd/meow/main.go` as `os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))`.
- [ ] **Step 4:** Run `go test ./internal/cli/` and expect PASS; run `go build -o /tmp/meow ./cmd/meow && /tmp/meow version` and expect `meow dev`.
- [ ] **Step 5: Commit** `feat: add cmd/meow entry point`.

### Task 2: Dependency guard for the CLI edition

**Files:**
- Create: `internal/cli/deps_test.go`
- Modify: `Makefile` (add a `depguard` target that runs `go test ./internal/cli -run TestNoPanelDeps`)

**Interfaces:**
- Consumes: `cmd/meow` from Task 1.

- [ ] **Step 1: Write the test** `TestNoPanelDeps` in `internal/cli/deps_test.go`: run `go list -deps ../../cmd/meow` via `os/exec`, fail if any output line has a prefix in the forbidden list from Global Constraints. Assert also that the same command for `../../cmd/lemp-panel` does contain `github.com/gofiber/fiber`, so the test proves it can detect them.
- [ ] **Step 2:** Run `go test ./internal/cli -run TestNoPanelDeps -v` and expect PASS.
- [ ] **Step 3:** Temporarily add `import _ "modernc.org/sqlite"` to `cmd/meow/main.go`, rerun and expect FAIL naming `modernc.org/sqlite`, then remove the import.
- [ ] **Step 4:** Add the `depguard` Makefile target and run `make depguard` (expect PASS).
- [ ] **Step 5: Commit** `test: keep panel dependencies out of cmd/meow`.

### Task 3: Release builds for both editions

**Files:**
- Modify: `Makefile` (replace the panel-only `release` target)
- Create: `tests/release_test.sh`

**Interfaces:**
- Produces: `make release-cli` and `make release-full` writing into `dist/`; `make release` runs both. Tarball roots hold bare files: `meow` (cli), `meow` and `lemp-panel` (full). Each tarball has `<name>.tar.gz.sha256` in `sha256sum` format (`<hash>  <name>.tar.gz`). `VERSION` defaults to `git describe --tags --always --dirty` and is injected into `meow/internal/cli.Version`.

- [ ] **Step 1: Write `tests/release_test.sh`** (POSIX sh, `set -eu`): run `make release-cli release-full VERSION=t1`, then assert the four tarballs and four `.sha256` files exist with the exact names from Global Constraints; the cli tarball lists exactly `meow`; the full tarball lists exactly `lemp-panel` and `meow`; `tar -xzOf` of `meowlemp-cli-linux-amd64.tar.gz meow` has an ELF header (`head -c4` equals `\177ELF`); the recorded hash matches (`shasum -a 256 -c` or `sha256sum -c` from inside `dist/`). Print `ok` per check, exit 1 on the first failure.
- [ ] **Step 2:** Run `sh tests/release_test.sh` and expect FAIL (targets missing).
- [ ] **Step 3:** Implement the targets in `Makefile`. `release-full` depends on the existing `web` target. Keep `release-full`'s `lemp-panel` build line identical in flags to the existing one. Remove the old `lemp-panel-linux-*` outputs (the bridge release publishes those separately).
- [ ] **Step 4:** Run `sh tests/release_test.sh` and expect all `ok`.
- [ ] **Step 5:** Add `dist/` to `.gitignore` if it is not there; **Commit** `build: release targets for cli and full editions`.

### Task 4: Edition-choosing `install.sh`

**Files:**
- Create: `install.sh`, `tests/install_test.sh`

**Interfaces:**
- Consumes: the tarball layout and names from Task 3.
- Produces: env knobs for tests only: `MEOW_BIN_DIR` (default `/usr/local/bin`), `MEOW_TTY` (default `/dev/tty`; the prompt reads from it).

- [ ] **Step 1: Write `tests/install_test.sh`.** It builds fake release assets in a temp dir (a tiny shell script named `meow` that prints `fake-meow $*`, tarred per edition and arch with `.sha256`), serves them via `MEOW_BASE_URL=file://<tmp>`, uses `MEOW_BIN_DIR=<tmp>/bin`, and fakes `uname -m` by putting a stub `uname` first on `PATH`. Cases, each asserting exit code, files and output: (a) `MEOW_EDITION=cli` installs only `meow` and `exec`s it with the args (`fake-meow site add x.com`); (b) `MEOW_EDITION=full` installs `meow` and `lemp-panel`; (c) no TTY (`MEOW_TTY=/nonexistent`) and no `MEOW_EDITION` installs cli; (d) `MEOW_TTY` pointing at a file containing `2` picks full, `1` picks cli; (e) bad checksum: exit non-zero, `MEOW_BIN_DIR` stays empty (the Review Focus cases); (f) arch `armv7l`: non-zero with "unsupported architecture"; (g) `MEOW_EDITION=bogus`: non-zero; (h) arm64 `uname -m` of `aarch64` selects the `arm64` asset.
- [ ] **Step 2:** Run `sh tests/install_test.sh` and expect FAIL (`install.sh` missing).
- [ ] **Step 3:** Implement `install.sh`: `#!/bin/sh`, `set -eu`; require root unless `MEOW_BIN_DIR` is set; `curl` required; map `uname -m` (`x86_64`/`amd64` to amd64, `aarch64`/`arm64` to arm64, otherwise exit 1); choose edition per Global Constraints (prompt text lists both with one-line descriptions, default `1` on empty input); download tarball and `.sha256` into a `mktemp -d`, verify (`sha256sum` or `shasum -a 256`), extract, install each binary via `install -m 0755` to a temp name in the destination dir then `mv` into place; `exec meow "$@"` from `MEOW_BIN_DIR`. Header comment documents the `curl ... | sudo sh` usage and the env knobs.
- [ ] **Step 4:** Run `sh tests/install_test.sh` (expect all cases `ok`) and `sh -n install.sh`. If `shellcheck` is installed run `shellcheck install.sh` and expect no findings.
- [ ] **Step 5: Commit** `feat: install.sh with edition choice`.

### Task 5: GitLab CI

**Files:**
- Create: `.gitlab-ci.yml`

**Interfaces:**
- Consumes: `make depguard`, `make release-cli`, `make release-full`, `tests/release_test.sh`, `tests/install_test.sh`, `install.sh`.

- [ ] **Step 1:** Write `.gitlab-ci.yml` with stages `check`, `release`. `check` jobs (image `golang:1.27`): `vet` (`go vet ./...`), `staticcheck` (`go install honnef.co/go/tools/cmd/staticcheck@latest && staticcheck ./...`), `test` (`go test ./...` after `make web` needs node and pnpm, so the job installs them or uses a node image layer; keep `web/build/.gitkeep` so tests compile without it), `depguard` (`make depguard`), `shellcheck` (image `koalaman/shellcheck-alpine`: `shellcheck install.sh tests/*.sh`), `scripts` (`sh tests/install_test.sh`). `release` job runs only on tags (`rules: if: $CI_COMMIT_TAG`): `make release`, then `glab release create` (or the Releases API with `curl`) uploading the eight files under `dist/` and linking each so `/-/releases/permalink/latest/downloads/<asset>` resolves.
- [ ] **Step 2:** Validate locally: `python3 -c 'import yaml,sys; yaml.safe_load(open(".gitlab-ci.yml"))'`. If `glab` is installed also run `glab ci lint`. Expect no error.
- [ ] **Step 3:** Run every command the `check` jobs run that is available locally (`go vet ./...`, `go test ./...`, `make depguard`, `sh tests/install_test.sh`, `sh tests/release_test.sh`) and expect success.
- [ ] **Step 4: Commit** `ci: checks and tagged release`.
