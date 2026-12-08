# Milestone 2: Foundations Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Port the bash foundation libraries (`ui`, `txn`, `state`, `htpasswd`, `render`) to Go under `internal/core/`, add a testable command runner (`sys`), and extend the panel's sealer into the shared `secrets` package with an encrypted credentials store.

**Architecture:** Every package takes its collaborators as arguments (a `sys.Runner`, an `io.Writer`, a root directory) so tests need no PATH stubs, no root and no network. Nothing in this milestone is wired into `cmd/meow` yet; later milestones call these packages. The panel keeps working: `internal/seal` and `internal/env` move to `internal/core/secrets` and `internal/core/state` with import paths rewritten and no behaviour change.

**Tech Stack:** Go 1.27.4 standard library only (no new dependencies). Oracle: `init/lib/*.sh` and `init/tests/*_test.sh` (read-only).

**Spec:** `docs/GO-MIGRATION.md` (sections: Secrets, Sealer extension, Milestone 2, Verification).

## Global Constraints

- Module `meow`; new code lives in `internal/core/{sys,ui,render,htpasswd,txn,state,secrets}`. `internal/core/...` must not import `internal/panel/...` or any of: `github.com/gofiber/fiber`, `modernc.org/sqlite`, `filippo.io/age`, `github.com/minio/minio-go`, `github.com/pkg/sftp`. `make depguard` must stay green and must now also cover the new packages (a CLI-reachable package must not pull panel-only deps).
- Standard library only. No new `go.mod` requirements.
- Behaviour matches the bash oracle in `init/lib/*.sh`; each task names the bash file and test it ports. Output strings in `ui` are byte-identical to bash for non-TTY, `LANG=C` output.
- `env.json` written by `state` must keep the schema and key order the panel reads (`family os nginx_conf_dir sites_root web_user php[] db`, `db` is `null` with no engine).
- Secrets never appear in argv, in `sys.Fake` recorded commands, or in logs. SQL or passwords go over `Cmd.Stdin`.
- `go vet ./...`, `staticcheck ./...` and `go test ./...` stay green after every task; `go test ./internal/panel...`-equivalent panel tests (`internal/{api,auth,helper,server,store,sysinfo,totp}`) must pass unchanged apart from import paths.
- Commits: one per task, message as given in the task. Do not touch `init/` or `panel/`.

## Review Focus

- Sealed data produced by the current `seal.Sealer` (no version byte, nil AAD) must still open after the extension; a fixture sealed by the old code is committed and tested.
- A sealed value moved to another context (different AAD/file name) or with one flipped byte must fail to open, never return garbage.
- `credentials.enc` writes are atomic (temp file + rename) and 0600; a crash mid-write leaves the old file intact.
- `txn` rolls back a newly created file (removes it) and restores an existing one byte-for-byte; a failed check never reloads a service.
- `htpasswd.Set` rejects user names outside `[A-Za-z0-9._-]+` (colon, newline) and leaves no temp file behind on any path.
- `render` fails on an unset `@VAR@` and passes `&` and `\` through untouched.
- `ui` masks `password…` values and `$apr1$…` hashes in the debug report, and the report file is mode 0600.

---

### Task 1: Relocate `seal` and `env` into `internal/core`

**Files:**
- Move: `internal/seal/` to `internal/core/secrets/` (package `secrets`), `internal/env/` to `internal/core/state/` (package `state`)
- Modify: every importer (`cmd/meow-panel/main.go`, `internal/{auth,server,helper}/**`); `internal/cli/deps_test.go` only if it names these paths

**Interfaces:**
- Produces: `meow/internal/core/secrets` with the unchanged `Sealer`, `ErrNoKey`; `meow/internal/core/state` with the unchanged `Env`, `PHP`, `DB`, `Load`. Callers change `seal.` to `secrets.` and `env.` to `state.`. No behaviour or signature changes.

- [ ] **Step 1:** Run `git mv` for both directories, rename the `package` clauses, and rewrite imports and identifiers in all importers (use `gofmt -r` or `sed` and review the diff). Keep the test files moving with their packages.
- [ ] **Step 2:** Run `go build ./... && go vet ./... && go test ./...` and expect PASS with the same test count as before the move (record the count from `go test ./... -json` or `-v | grep -c '^--- PASS'` before and after in the report).
- [ ] **Step 3:** Run `make depguard` and expect PASS.
- [ ] **Step 4: Commit** `refactor: move seal and env into internal/core`.

### Task 2: `sys` — command runner with a fake

**Files:**
- Create: `internal/core/sys/sys.go`, `internal/core/sys/fake.go`, `internal/core/sys/sys_test.go`

**Interfaces:**
- Produces:
```go
type Cmd struct { Name string; Args []string; Stdin io.Reader; Env []string; Dir string }
type Result struct { Stdout, Stderr []byte; ExitCode int }
type Runner interface { Run(ctx context.Context, c Cmd) (Result, error) }
// *ExitError is returned (with Result filled) when the process starts and exits non-zero.
type ExitError struct { Cmd Cmd; Code int }
func (e *ExitError) Error() string
func (c Cmd) String() string            // "name arg arg", used in logs and tests; never includes Stdin or Env
type Exec struct{}                      // Runner backed by os/exec; Env nil = inherit, Stdin nil = empty
type Fake struct { /* guarded by a mutex */ }
func NewFake() *Fake
func (f *Fake) On(cmdline string, r Result, err error) // exact match on Cmd.String(); first match wins, later calls to On for the same line replace it
func (f *Fake) Run(ctx context.Context, c Cmd) (Result, error) // records the call; unmatched commands succeed with empty output
func (f *Fake) Calls() []Cmd
func (f *Fake) Lines() []string          // Calls() mapped through String()
func (f *Fake) Stdins() [][]byte         // Fake.Run drains each call's Stdin (nil = empty) so tests can assert what was piped, index-aligned with Calls()
```

- [ ] **Step 1: Write failing tests** in `sys_test.go`: `TestExecRunsAndCaptures` (`Exec{}.Run` of `sh -c 'echo out; echo err >&2'` returns Stdout `out\n`, Stderr `err\n`, nil error), `TestExecExitError` (`sh -c 'exit 3'` returns `*ExitError` with Code 3 and Result.ExitCode 3), `TestExecStdinAndEnv` (`cat` echoes Stdin; `sh -c 'echo $X'` with `Env: []string{"X=1"}` prints `1`), `TestExecMissingBinary` (non-`*ExitError` error), `TestFakeRecordsAndMatches` (On/Run/Calls/Lines/Stdins, unmatched succeeds, `On(..., ExitError)` propagates), `TestCmdStringHidesStdin` (a Cmd with Stdin and Env set prints only name and args).
- [ ] **Step 2:** Run `go test ./internal/core/sys/` and expect a compile failure.
- [ ] **Step 3:** Implement per the Interfaces block. `Exec` uses `exec.CommandContext`; copy `c.Env` verbatim when non-nil.
- [ ] **Step 4:** Run `go test ./internal/core/sys/ && go vet ./internal/core/sys/` and expect PASS.
- [ ] **Step 5: Commit** `feat: sys command runner with fake`.

### Task 3: `ui` — messages, steps, summary, table, run, debug report

**Files:**
- Create: `internal/core/ui/ui.go`, `internal/core/ui/debug.go`, `internal/core/ui/ui_test.go`
- Ports: `init/lib/ui.sh`, `init/tests/ui_test.sh` (read both)

**Interfaces:**
- Consumes: `sys.Runner`, `sys.Cmd`.
- Produces:
```go
type Options struct {
    Out, Err   io.Writer      // stdout / stderr
    LogPath    string         // "" = no log file; appended, failures to write are ignored
    DebugDir   string         // default /var/log
    TTY        bool           // colour and spinner only when true (the caller passes term detection; NO_COLOR handled by the caller via Colour)
    Colour     bool
    Unicode    bool
    DryRun     bool
    Version    string         // printed in the debug report header
    Runner     sys.Runner     // used by Run
    Now        func() time.Time // default time.Now; tests inject
}
func New(o Options) *UI
func (u *UI) Info(format string, a ...any)
func (u *UI) OK(format string, a ...any)
func (u *UI) Warn(format string, a ...any)          // stderr
func (u *UI) Title(s string)
func (u *UI) StepsTotal(n int); func (u *UI) Step(s string)
func (u *UI) Summary(title string, kv ...string)    // empty values skipped; values never logged
func (u *UI) Table(rows ...string)                  // "A|B|C"; header row only on a TTY
func (u *UI) Dot(state string) string               // "active" green, "" dim, other red
func (u *UI) DrySkip(what string) bool              // prints "[dry-run] what" and returns true when DryRun
func (u *UI) Run(ctx context.Context, desc string, c sys.Cmd) error // dry-run preview "[dry-run] desc: cmdline"; output appended to log; on failure prints the last 15 log lines to Err, writes the debug report, returns an error "Failed: desc (full log: PATH)"
func (u *UI) DebugReport(reason string) (path string)
func (u *UI) Fail(err error)                        // prints "\n  x error: msg" to Err (the Go analogue of die: callers return errors, main prints once)
```
  Non-TTY, non-unicode output is byte-identical to bash (`  * hi`, `  + done`, `  ! warning: careful`, `[2/3] two` preceded by a blank line, symbols `*`/`+`/`!`/`x`, rule `-`). The spinner is only drawn when `TTY` is true; keep it simple (a goroutine writing `\r`, stopped before the result line).

- [ ] **Step 1: Write failing tests** mirroring every `eq` in `ui_test.sh`: info/ok/warn plain, no escape bytes when `Colour` is false, step counter (`[2/3] two`), summary skips empty and aligns (`" -- Site ---…"` exact, rule of 44 `-`), table alignment with no header off a TTY, dot ascii, `Run` ok prints `  * say hello` and logs `RUN echo hello`, `Run` failure (Fake returns `*ExitError` exit 3): error text `Failed: break it`, debug file `meow-lemp-debug-*.log` written in `DebugDir` with mode 0600, contains `failed command:` with the cmdline and `exit 3`, and contains neither `hunter2` nor `apr1` after the log had `db password: hunter2 and $apr1$abc$def` appended, `DrySkip` false when not dry and prints `  * [dry-run] hello` when dry, `Run` when dry prints `  * [dry-run] do it: false` and does not call the runner (assert `Fake.Calls()` empty). Add `TestSummaryValuesNotLogged` (a value passed to `Summary` is absent from the log file).
- [ ] **Step 2:** Run `go test ./internal/core/ui/` and expect a compile failure.
- [ ] **Step 3:** Implement. Masking uses two regexps equivalent to the bash `sed`: `([Pp][Aa][Ss][Ss][A-Za-z_]*[=: ]+)[^ ]+` replaced by `${1}***` and `\$apr1\$[^ :]*` replaced by `***`. The debug report also includes `uname`-free header lines only (`meow VERSION  TIME`, `reason:`, `failed command:`); system probes (systemctl, journalctl) are added later by the commands that own them, not here.
- [ ] **Step 4:** Run `go test ./internal/core/ui/ && go vet ./internal/core/ui/ && staticcheck ./internal/core/ui/` (staticcheck if installed) and expect PASS.
- [ ] **Step 5: Commit** `feat: ui package (port of lib/ui.sh)`.

### Task 4: `render` and `htpasswd`

**Files:**
- Create: `internal/core/render/render.go`, `internal/core/render/render_test.go`, `internal/core/htpasswd/htpasswd.go`, `internal/core/htpasswd/apr1.go`, `internal/core/htpasswd/htpasswd_test.go`
- Ports: `init/lib/render.sh`, `init/tests/render_test.sh`, `init/lib/htpasswd.sh`, `init/tests/htpasswd_test.sh`; goldens in `testdata/golden/`, templates in `templates/` (already in the repo)

**Interfaces:**
- Produces:
```go
// package render
func Render(tpl string, vars map[string]string) (string, error) // replaces every @NAME@; error "template has an unset variable: @NAME@" naming the first leftover (pattern @[A-Z_]+@); values inserted literally
func File(path string, vars map[string]string) (string, error)  // reads path then Render; result ends with exactly one "\n" like bash printf '%s\n'
// package htpasswd
func Set(path, user, pass string) error // add or replace user; apr1/MD5; file mode 0640; atomic (temp in same dir + rename); creates parent dir 0755; no temp left on any error path; user must match ^[A-Za-z0-9._-]+$
func Apr1(pass, salt string) string     // "$apr1$<salt>$<hash>"
func Verify(hash, pass string) bool
```
  `Set` does not chown (the caller owns that when root); document it in the doc comment.

- [ ] **Step 1: Write failing tests.** `render_test.go`: golden tests for the same eight cases as `render_test.sh` (`vhost-{php,static,wordpress,laravel}.conf` with the `V` vars and `PMA=""`, `vhost-php-pma.conf`, `pma.conf`) reading `../../../templates/<tpl>` and `../../../testdata/golden/<name>` (find the exact golden names with `ls testdata/golden`), plus `TestSpecialCharacters` (`SOCK=/a&b\c` yields `unix:/a&b\c;`) and `TestUnsetVariable`. `htpasswd_test.go`: `TestApr1KnownVector` (compute the vector once with `openssl passwd -apr1 -salt 8sFt66rZ 'myPassword'` and hardcode it), `TestSetVerifySpecialChars` (`s3cret p&ss$`), wrong password rejected, replace keeps other users and leaves one line per user, mode 0640, no temp files left in the directory, `bad:user` and `bad\nuser` rejected, and `TestApr1MatchesOpenSSL` that skips with `t.Skip` when `openssl` is missing and otherwise compares 20 random password/salt pairs to `openssl passwd -apr1 -salt`.
- [ ] **Step 2:** Run both packages' tests and expect compile failures.
- [ ] **Step 3:** Implement. Apr1 is the standard Apache MD5-crypt (1000 rounds, custom base64 alphabet `./0-9A-Za-z`); salt is 8 random characters from that alphabet in `Set`.
- [ ] **Step 4:** Run `go test ./internal/core/render/ ./internal/core/htpasswd/` and expect PASS; check `git status` shows no stray temp files.
- [ ] **Step 5: Commit** `feat: render and htpasswd packages`.

### Task 5: `txn` — snapshot, validate, commit or roll back

**Files:**
- Create: `internal/core/txn/txn.go`, `internal/core/txn/txn_test.go`
- Ports: `init/lib/txn.sh`, `init/tests/txn_test.sh`

**Interfaces:**
- Consumes: `sys.Runner`, `ui.UI`.
- Produces:
```go
// Host is what txn needs from the distro layer (implemented in milestone 3; faked here).
type Host interface {
    NginxFixLabels(ctx context.Context) error
    PHPFPMBin(ver string) string
    PHPFPMService(ver string) string
    Reload(ctx context.Context, svc string) error
    Restart(ctx context.Context, svc string) error
}
type Txn struct { /* unexported: runner, ui, host, dir, files */ }
func New(r sys.Runner, u *ui.UI, h Host) *Txn
func (t *Txn) Begin(files ...string) error          // snapshot; missing file is removed on rollback; a second Begin discards the previous snapshot
func (t *Txn) Check(ctx context.Context, targets ...string) error // targets "nginx" | "php-fpm:VER"; on rejection rolls back, returns an error naming the target ("PHP-FPM 8.3 rejected the new configuration; the change was rolled back"); the open change stays open on success
func (t *Txn) Commit(ctx context.Context, restart bool, targets ...string) error // Check, drop snapshot, then reload (or restart) each target's service; with no targets just keeps the change; dry-run (ui) still validates but does not reload/restart
func (t *Txn) Rollback() error
```
  Validation commands: `nginx -t`, and `<PHPFPMBin(ver)> -t`, run via the Runner with output appended through `ui` log; after `nginx -t` always call `NginxFixLabels` (as bash does, pass or fail). Restores write the original bytes back into the same path (preserving the file's mode and ownership: write in place, not rename).

- [ ] **Step 1: Write failing tests** with `sys.Fake` and a recording fake `Host`, using real temp files, one per `eq` in `txn_test.sh`: commit nginx keeps change and reloads `nginx`; nginx rejection (Fake `On("nginx -t", ..., exit 1)`) returns error, restores the existing file, removes the new file, no reload; commit `php-fpm:8.3` reloads `php8.3-fpm` (Host maps ver to service); `restart=true` restarts; php-fpm rejection with targets `nginx php-fpm:8.3` rolls back and reloads nothing; `Check` rejection rolls back before a later edit; `Check` pass keeps the change open and a later failing `Commit` rolls back the later edit too; commit with no target keeps without reload; `Rollback` restores; dry-run validates but does not call `Reload`. Add `TestRollbackPreservesMode` (0640 file restored with mode 0640) and `TestSecondBeginDiscardsFirst`.
- [ ] **Step 2:** Run `go test ./internal/core/txn/` and expect a compile failure.
- [ ] **Step 3:** Implement per Interfaces; snapshots live in a `os.MkdirTemp` dir removed on commit, rollback and re-Begin.
- [ ] **Step 4:** Run `go test ./internal/core/txn/ && go vet ./internal/core/txn/` and expect PASS.
- [ ] **Step 5: Commit** `feat: txn package (port of lib/txn.sh)`.

### Task 6: `state` — state file and `env.json` writer

**Files:**
- Modify: `internal/core/state/` (from Task 1; keep `env.go` and its tests untouched)
- Create: `internal/core/state/state.go`, `internal/core/state/state_test.go`
- Ports: `init/lib/state.sh`, `init/tests/state_test.sh`

**Interfaces:**
- Produces:
```go
type Store struct { Root string; SitesRootEnv string; Version string; Now func() time.Time } // Root prefixes both paths (tests; "" = real /); SitesRootEnv is the value of MEOW_SITES_ROOT passed in by the caller (no os.Getenv inside)
func (s Store) File() string        // Root + /etc/meow-lemp/state
func (s Store) EnvFile() string     // Root + /etc/lemp/env.json
func (s Store) Get(key string) string                 // last matching "key=" line; "" if unset or unreadable
func (s Store) Set(key, value string) error           // replace or append, other keys kept, atomic; when key == "sites_root" and env.json exists, rewrite its sites_root (other fields untouched)
func (s Store) SitesRoot() string                     // SitesRootEnv, else Get("sites_root"), else "/var/www"
func (s Store) WriteInstalled(dry bool) error         // writes installed=YYYY-MM-DD, version=, sites_root= (that order); no-op when dry
type EnvInput struct { Family, OSID, OSVersion, NginxDir, WebUser, DBEngine, DBService string; PHP []PHP }
func (s Store) WriteEnv(in EnvInput) error            // env.json, compact, schema and key order as the bash jq output; php entries carry ver fpm_service fpm_bin pool_dir ini_dir sock_dir; db is null when DBEngine == ""; DBService defaults to DBEngine
func (s Store) LoadEnv() (*Env, error)                // wraps Load(EnvFile()); error "No <path> - run 'meow install' first." when missing
```
- [ ] **Step 1: Write failing tests** mirroring every `eq` in `state_test.sh` under `t.TempDir()` as `Root`: paths; `Get` without a file returns "" ; sites root default `/var/www`; dry `WriteInstalled` writes nothing; `WriteInstalled` records keys in order `installed version sites_root` with `sites_root` from `SitesRootEnv`; `Set` appends then replaces without duplicating and keeps other keys; `SitesRootEnv` overrides state; `Set("sites_root")` with no env.json does not create it; `WriteEnv` equals the exact JSON string asserted in the bash test (debian 12, php 8.3, mariadb, nginx dir under the temp root); no php and no db yields `[[],null]` for `[.php,.db]`; `Set("sites_root", "/srv/a \"b\"")` updates env.json with correct JSON quoting and leaves `web_user`; other keys are not mirrored; `LoadEnv` reads an existing minimal env.json (php `[{"ver":"8.3"},{"ver":"8.2"}]` plus db mysql) and round-trips with `WriteEnv`; missing env.json errors. Add `TestStateFileMode` (0644 state file, directory 0755) matching what bash created with the default umask.
- [ ] **Step 2:** Run `go test ./internal/core/state/` and expect a compile failure.
- [ ] **Step 3:** Implement. `Set` rewrites env.json by decoding into `map[string]json.RawMessage`-preserving ordered structure only if key order of untouched fields is preserved; if that is not simple, decode into the writer's own ordered struct and re-encode (the panel reads by key, but keep output identical to `WriteEnv`'s order).
- [ ] **Step 4:** Run `go test ./internal/core/state/ && go vet ./internal/core/state/` and expect PASS (the existing `env_test.go` tests too).
- [ ] **Step 5: Commit** `feat: state store and env.json writer`.

### Task 7: Sealer extension — versioned format, AAD, key path, legacy fallback

**Files:**
- Modify: `internal/core/secrets/seal.go` (from Task 1; keep the existing exported API working)
- Create: `internal/core/secrets/seal_test.go`, `internal/core/secrets/testdata/legacy.sealed`, `internal/core/secrets/testdata/legacy.key`, `internal/core/secrets/creds.go` (systemd-creds key wrapping), `internal/core/secrets/creds_test.go`

**Interfaces:**
- Consumes: `sys.Runner` (for `systemd-creds`).
- Produces (existing methods keep their signatures and behaviour for existing callers):
```go
func (s *Sealer) Seal(plain []byte) ([]byte, error)             // unchanged signature: now writes the NEW format with empty context
func (s *Sealer) Open(sealed []byte) ([]byte, error)            // tries the new format, falls back to legacy (no version byte, nil AAD)
func (s *Sealer) SealCtx(ctx string, plain []byte) ([]byte, error)   // new format: version byte 0x01 | nonce | ciphertext; AAD = 0x01 || ctx
func (s *Sealer) OpenCtx(ctx string, sealed []byte) ([]byte, error)  // new format with AAD ctx; legacy fallback only when ctx == "" (a context-bound caller never accepts legacy data)
type Sealer struct { Path string; Runner sys.Runner /* optional */; Wrap bool /* use systemd-creds to wrap the key file */ ... }
```
  Key file location is just `Path`; core callers pass `/etc/meow-lemp/credentials.key` (mode 0400 accepted by the existing `Perm()&0o077 != 0` check; creating a new key uses 0600 then the caller may chmod). With `Wrap` true and `systemd-creds` available (`Runner` probe `systemd-creds --version` exit 0), the key file holds the output of `systemd-creds encrypt --with-key=host --name=meow-lemp-credentials - -` fed the raw key over `Cmd.Stdin`, and is read back with `systemd-creds decrypt`; without it (probe fails) the plain key file is used. A wrapped key file is detected by a `meow-wrapped\n` prefix so the same `Path` can be opened either way.

- [ ] **Step 1: Write failing tests.** Generate the legacy fixture first with the CURRENT code before editing (`seal.Sealer` at `Path`=a fixed 32-byte key file, sealing the text `legacy secret`); commit `legacy.key` (mode 0600 in a test copy: tests copy it into `t.TempDir()` with 0600) and `legacy.sealed`. Tests: `TestLegacyFixtureOpens` (both `Open` and `OpenCtx("", ...)` return `legacy secret`), `TestLegacyRejectedWithContext` (`OpenCtx("x", legacy)` errors), `TestRoundTripNewFormat` (first byte of `SealCtx` output is `0x01`; `OpenCtx` same ctx works), `TestWrongContextFails`, `TestTamperFails` (flip each of: version byte, one nonce byte, one ciphertext byte, last byte; every one errors and none returns data), `TestShortInput`, `TestKeyModes` (0400 key accepted, 0644 rejected, wrong length rejected), `TestKeyCreatedOnce` (0600, `O_EXCL` race: two concurrent `Seal` calls on a fresh path produce one key and both outputs open), `TestNoKeyPath` (`ErrNoKey`), `TestWrappedKey` using `sys.Fake` (`On("systemd-creds --version", ok)`, encrypt and decrypt handlers returning a fixed wrapped blob/the raw key; assert the raw key never appears in `Fake.Lines()` and is passed only via `Stdin` — read the recorded `Cmd.Stdin`-captured bytes via a fake that drains it), `TestWrapFallsBackWithoutSystemdCreds`.
- [ ] **Step 2:** Run `go test ./internal/core/secrets/` and expect FAIL/compile errors for the new methods; `TestLegacyFixtureOpens` must already fail to compile only because of missing helpers, not because the fixture is wrong (verify it by running the fixture against the old code before editing).
- [ ] **Step 3:** Implement. Do not change `Seal`'s signature. Existing panel callers (`auth`, `server/monitor.go`, `server/backups.go`) need no edit; adding contexts for them is deferred to the milestone that switches them over (note it in the report, do not do it here).
- [ ] **Step 4:** Run `go test ./... && go vet ./...` and expect PASS (the panel's own tests exercise `Seal`/`Open` and must be unchanged).
- [ ] **Step 5: Commit** `feat(secrets): versioned sealed format with AAD and optional systemd-creds`.

### Task 8: Encrypted credentials store

**Files:**
- Create: `internal/core/secrets/store.go`, `internal/core/secrets/store_test.go`
- Ports (semantics): `init/lib/creds.sh` (`cred_save`, `rand_pass`)

**Interfaces:**
- Consumes: `Sealer.SealCtx/OpenCtx` from Task 7.
- Produces:
```go
const StoreContext = "credentials.enc/v1"
type Store struct { Path string /* credentials.enc */; Sealer *Sealer }
func (s *Store) List() ([]string, error)                 // sorted names, no values
func (s *Store) Get(name string) (string, bool, error)
func (s *Store) Set(name, value string) error            // read-modify-write, whole file resealed with a fresh nonce
func (s *Store) Delete(name string) error                // missing name is not an error
func (s *Store) Import(plaintextPath string) (int, error) // reads bash `key=value` lines (later duplicates win), Sets each, returns count; does NOT delete the plaintext file (the caller does, after verifying)
func RandPass(n int) (string, error)                     // n chars from [A-Za-z0-9] via crypto/rand, rejection sampled (no modulo bias); n <= 0 means 24
```
  The file is a sealed JSON object (`map[string]string`) bound to `StoreContext`; mode 0600; parent dir created 0700; written atomically (temp file in the same dir, fsync, rename). Names must match `^[A-Za-z0-9._-]+$`. A missing file is an empty store. A corrupt or wrong-context file returns an error and is never overwritten by `Set`.

- [ ] **Step 1: Write failing tests:** set/get/list/delete round trip across a fresh `Store` instance (re-reads from disk); `List` returns names only (assert values absent from the sealed file bytes and from the list); file mode 0600 and dir 0700; two `Set`s produce different ciphertexts for the same content; atomicity (`TestSetLeavesNoTempFiles`; `TestCorruptFileNotOverwritten` — truncate the file, `Set` errors and the bytes are unchanged); `TestWrongKeyFails`; `TestImportBashFormat` (lines `db_root=a`, `site_x=b=c` (value containing `=` kept), blank line skipped, duplicate later wins); bad name rejected; `TestRandPass` (length, charset, two calls differ, `n<=0` gives 24).
- [ ] **Step 2:** Run `go test ./internal/core/secrets/` and expect a compile failure.
- [ ] **Step 3:** Implement per Interfaces.
- [ ] **Step 4:** Run `go test ./internal/core/secrets/ && go vet ./...` and expect PASS.
- [ ] **Step 5: Commit** `feat(secrets): encrypted credentials store`.

### Task 9: Close out the milestone

**Files:**
- Modify: `internal/cli/deps_test.go` (extend the CLI dependency guard so it also fails if any `meow/internal/core/...` package reachable from `cmd/meow` imports a forbidden prefix; the guard already walks `go list -deps`, so only a control assertion is needed: `go list -deps ./internal/core/...` contains none of the forbidden prefixes), `docs/GO-MIGRATION.md` (mark milestone 2 done with the final package list and the two deferred notes: panel callers adopt `SealCtx` when milestone 5 switches them; `ui` debug report gets system probes from the commands that own them)

- [ ] **Step 1:** Add the `internal/core/...` assertion to `TestNoPanelDeps` (or a sibling test) and run `go test ./internal/cli -run TestNoPanelDeps -count=1` expecting PASS.
- [ ] **Step 2:** Update the doc; run `go vet ./... && go test ./... && make depguard && sh tests/install_test.sh && sh tests/release_test.sh` and expect all green.
- [ ] **Step 3: Commit** `docs: milestone 2 done; extend dependency guard to internal/core`.
