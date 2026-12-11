# CLI polish (UX Batch 2)

**Goal:** make `meow` easier to discover and automate: useful help text, install flags that mirror the env presets, errors that say which input is missing, and consistent `--extras-only` behaviour.

**Spec:** none. The approved UX plan (`/Users/meow/.claude/plans/check-current-codebase-joyful-hippo-of-4f924522-04ba-4f98-a833-dc03f5456b07.md`, "Batch 2") is the authority.

## Global Constraints

- Go module `meow`. The CLI uses cobra and lives in `internal/cli/`. Prompts and output helpers are in `internal/core/ui/`.
- Commits follow Conventional Commits as described in `AGENTS.md`: `<type>(<scope>): <summary>`, imperative, lowercase start, no trailing period, about 72 chars. Scopes: `cli`, `install`. End every commit message with the line `Co-Authored-By: Claude Sonnet 5.5 <noreply@anthropic.com>`.
- `go vet ./internal/...` and `go test ./internal/cli/ ./internal/core/...` must pass before each commit. If a task touches install prompts or install.sh, `python3 tests/installer_pty.py` must also pass.
- User-facing copy is plain, active voice, and names things the way a server admin would. Never show raw internal ids (`pma`) where a label exists (`stack.ExtraLabel`).
- Don't change the existing `MEOW_*` environment preset names or their behaviour. New flags are alternatives to them, not replacements.

## Task 1: Help text for setup, server and info commands

Files: `internal/cli/cli.go`, `install.go`, `tune.go`, `info.go`, `dashboard.go`, `doctor.go`, `backup.go`, `service.go`, `security.go`, `isolation.go`, `panel.go`, `panel_reset.go`, `secret.go`.

There are no `Long` or `Example` fields anywhere today, and some `Short`s are bare subcommand lists such as `"harden | fail2ban"`.

For every `cobra.Command` in these files:
- **Short:** a lowercase-start description of what the command does, with no trailing period and no `a | b` subcommand lists. Keep under about 60 characters. A parent command describes the area, e.g. `security` → `"harden the server and manage fail2ban"`.
- **Long:** add one to every command that has flags, arguments or side effects worth knowing about: 1–3 full sentences saying what it changes and when to use it. Mention `sudo` when the command needs root.
- **Example:** add one to every leaf command that takes arguments or flags: 1–3 realistic invocations, each line indented two spaces, starting with `meow`.
- **Install command:** its Long must list the unattended presets an operator is most likely to need: `MEOW_YES=1`, `MEOW_INSTALL_PROFILE`, `MEOW_DB_ENGINE`, `MEOW_PHP_VERSION`, `MEOW_EXTRAS`, `MEOW_PANEL_DOMAIN`. Its Short becomes `"set up nginx, a database, PHP and optional apps"`.
- Read each command's RunE before writing its copy, so the text describes the real behaviour.

Add one test in `internal/cli/cli_test.go` that walks the whole command tree (`NewRootWith`) and fails on any `Short` that contains `" | "`, is empty, or ends with a period, ignoring cobra's built-in `help` command. It will keep failing until Task 2 fixes the remaining files, so mark it `t.Skip("enabled in task 2")` in this task, with a comment saying so.

Commit: `docs(cli): describe setup and server commands in help`.

## Task 2: Help text for sites, apps, databases and PHP

Files: `internal/cli/site.go`, `apps.go`, `db.go`, `php.go`.

Apply exactly the same rules as Task 1 to every command in these files. For example, `site` → `"create, list and remove sites"`, and `pma` (`apps.go`) → `"manage phpMyAdmin on its own domain"`.

Then remove the `t.Skip` from the help-text test added in Task 1 and make sure it passes for the whole tree.

Commit: `docs(cli): describe site, app, database and php commands in help`.

## Task 3: Install flags that mirror the env presets

`meow install` currently has `--dry-run`, `--resume`, `--extras-only` and `--upgrade-packages`. Add:

| Flag | Preset it sets |
|---|---|
| `--yes` | `MEOW_YES=1` |
| `--profile web\|panel\|custom` | `MEOW_INSTALL_PROFILE` |
| `--db mariadb\|mysql\|none` | `MEOW_DB_ENGINE` |
| `--php 8.3` | `MEOW_PHP_VERSION` |
| `--panel-domain panel.example.com` | `MEOW_PANEL_DOMAIN` |

- A flag that is set wins over the env variable. A flag that isn't set leaves the env value alone.
- Validate `--profile` and `--db` against the allowed values before anything runs. On a bad value, return an error that names the allowed values.
- **Reuse the existing overlay:** `resumePendingApps` in `internal/cli/install.go` already overlays presets on `e.getenv` and `e.prompter.Getenv`. Extract that into one helper, e.g. `func (e *cliEnv) withPresets(presets map[string]string) (restore func())`, use it in both places, and keep `resumePendingApps` behaving the same.
- **`--yes` and the stack:** some code reads `MEOW_YES` once at construction time (`internal/cli/runtime.go`, around `Yes: getenv("MEOW_YES") == "1"` in the stack options). Check that `--yes` really makes the run non-interactive end to end: the review is skipped and no prompt blocks. If the stack's captured value matters, update it too.
- **Tests:** add tests in `internal/cli/install_flow_test.go` style:
  - `install --dry-run --yes --profile web --db none --php 8.3` previews without reading input, and its output shows PHP 8.3 and no database.
  - A bad `--profile` is rejected.
  - A set flag beats a conflicting env preset.

Commit: `feat(install): add flags for unattended install choices`.

## Task 4: Say which preset is missing when no input is available

`ui.ErrNoInput` (`internal/core/ui/prompt.go`) reads `"no input available; set MEOW_* variables for unattended use"`, so it never says *which* variable.

- When a `Prompter` method that knows its question name (`Ask`, `AskYN`, `AskValidated`, `AskSecret`, `Choose`, `AskQuestion`, and any similar method) fails because no input is available, return an error that wraps `ErrNoInput` (so `errors.Is(err, ui.ErrNoInput)` still holds) and reads like: `no answer for "Database engine": set MEOW_DB_ENGINE or run in a terminal`.
- Don't wrap twice when errors pass through nested prompter calls.
- Leave other `ErrNoInput` returns outside the prompter (stack packages, update) unchanged. They don't have the question name.
- Check every `errors.Is(err, ui.ErrNoInput)` call site still behaves the same (e.g. `internal/cli/install.go` around the PHP preset handling).
- **Tests:** add unit tests in `internal/core/ui/` for `Choose` and `Ask` with nil `In` and no preset: check the error message names the variable and that `errors.Is` still holds.

Commit: `fix(cli): name the missing preset when a prompt cannot be answered`.

## Task 5: Consistent `--extras-only` confirmation and coloured CLI errors

1. **Confirmation:** `installExtrasOnly` (`internal/cli/install.go`) only asks `"Apply this optional setup?"` when the plan includes the panel. Ask for every non-empty plan on an interactive run, keeping the existing conditions: TTY, not dry run, not `MEOW_YES`. Keep the question name `INSTALL_CONFIRM` so presets still work. A declined confirmation prints `Optional setup cancelled.` and exits 0.
2. **Error output:** `RunWith` in `internal/cli/cli.go` prints `meow: <err>` to stderr.
   - Keep that exact text, because scripts and tests depend on it.
   - When stderr is a terminal and colour is allowed (`NO_COLOR` unset, `TERM` not `dumb`), print the `meow:` prefix in bold red. Use `term.IsTerminal` from `github.com/charmbracelet/x/term`, which is already a dependency.
   - Don't colour non-terminal output.
   - Make the colour decision through an injectable check so the test doesn't need a real terminal.
3. **Tests:** cover the confirmation for a non-panel app (e.g. composer) on an interactive run, and both the coloured and plain error output.

Commit: `fix(cli): confirm every optional setup and colour error output`.
