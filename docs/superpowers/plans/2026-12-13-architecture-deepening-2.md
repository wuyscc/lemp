# Architecture deepening, round 2 (six candidates)

Spec: the architecture review of 2026-12-13 (second report). Vocabulary: `codebase-design` skill (module, interface, depth, seam, adapter, leverage, locality). Domain terms from `GLOSSARY.md`; `docs/adr/` is binding unless a task says to correct one.

## Global Constraints

- Behaviour-preserving refactors. No API, wire-format, SQL schema or CLI-flag changes unless a task says so. `internal/panel/server/openapi.json` must still match routes (`go test ./internal/panel/server -run OpenAPI`).
- Before every commit: `go build ./... && go vet ./... && go test ./...`, `go run honnef.co/go/tools/cmd/staticcheck@latest ./...` (clean), and for web changes `cd web && pnpm check && pnpm test`. Run `gofmt -l` on touched files.
- Replace, don't layer: when behaviour moves behind a new interface, delete the tests that only covered the shallow pieces and test through the new interface. No dead wrappers.
- No seam without two adapters (production + test fake).
- Commits follow AGENTS.md (Conventional Commits, `refactor(<scope>): ...`, lowercase), one logical change each, ending with `Co-Authored-By: Claude Sonnet 5.5 <noreply@anthropic.com>`. Never create tags. Never touch `.claude/`. Work only in this worktree; do not push or merge.
- Security-sensitive: tasks 1-3 touch login, lockout, roles and audit. Every existing security test must keep passing unchanged in meaning.

## Task 1: One login-attempt module in auth

Files: `internal/panel/auth/auth.go` (locked, fail, verifyLogin, Authenticate, Login ~181-302), `mfa.go` (CompleteMFA, verifySensitive ~64-100, 268-306), `ipban.go` (failIP, clearIPFailures), `webauthn.go` (passkey finish), `internal/panel/server/auth.go` (login, login2fa, loginPasskeyFinish ~157-280), tests.

Problem: the cycle "build ip|username key, check locked, fail on a bad factor, on success clear login_failures and IP failures" is hand-copied in Authenticate, CompleteMFA, passkey finish and verifySensitive, and has diverged: verifySensitive clears login_failures but not IP failures; Authenticate ignores Exec errors; `fail` re-derives the IP by splitting the key; `Login` duplicates `Authenticate` and is only used by tests; the three server handlers repeat the same error-to-HTTP switch with inconsistent audit detail.

Do:
1. Introduce one auth-internal attempt module that takes the identity (ip, username) and owns: lockout check, failure recording (per-user lockout AND per-IP ban), success reset, and a single outcome value. Callers become thin. Pure parts (ban length, window arithmetic) testable without SQLite.
2. Decide the verifySensitive divergence explicitly: a successful sensitive re-verification must reset both counters like CompleteMFA does, unless that weakens the ban (then document why not). Record the decision in the report.
3. Delete `Login` (migrate its tests to `Authenticate`/the new interface). Handle Exec errors consistently (return them).
4. Server: one error-to-HTTP mapper for locked / invalid / banned / mfa outcomes used by login, login2fa and passkey finish, with consistent audit detail (fixed text only; never user input).
5. Tests through the new interface, table-driven: lockout at 5, ban at 10 in 15 min, escalation and cap, success reset, live-session exemption, per-user vs per-IP isolation. Existing ipban/lockout tests keep their assertions.

Done when no file other than the new module writes `login_failures` or `ip_failures`.

## Task 2: One route access table

Files: `internal/panel/server/server.go` (~96-265 registrations), `server/auth.go` (requireAuth, viewerMayPost, mustChangeAllowed, requireAdmin ~63-123), `server/security_audit.go` (actionOverrides ~77-100), `openapi.json`, `openapi_test.go`, `web/src/lib/nav.ts`, `web/src/lib/api/users.ts`, `web/src/routes/settings/SettingsForm.svelte`, `web/src/routes/security/+page.svelte`.

Problem: a route's access class (public / session-only / admin / viewer-may-POST / allowed-while-must-change / token read scope) is encoded in the wrapper chain on the registration, two string-keyed maps, and (for audit) an override map; the web re-derives admin as `(role ?? 'admin') === 'admin'` in four files. They can silently disagree.

Do:
1. Declare each route's access class and audit label once, in one place (a route policy table keyed by method+pattern, or a registration helper that takes the class). The middleware's special cases (viewerMayPost, mustChangeAllowed, session-only, admin) read from it instead of separate maps.
2. Add a test in the style of `TestActionPolicyTable` (helper package): literal rows for every non-default route, exhaustive both ways (every registered route has an entry; every entry is a registered route), so a new route cannot be added without declaring its class. Verify the test fails when a class is changed.
3. Extend `openapi_test` if cheap to assert the spec's security annotation matches the class; if not cheap, leave a note.
4. Web: add one `can(user, capability)` helper in `web/src/lib/` (capabilities: at least `admin`, `write`), replace the four scattered role comparisons, unit test it in `web/test/`. Do not add new UI gating.
5. ADR 0002: keep it true; note the table is where an access class is declared.
Do not change which routes require which class.

## Task 3: Explicit audit events

Files: `server/security_audit.go` (auditActor, auditAttempt, auditLog, actionOverrides, actionLabel ~20-130), `server/auth.go` (ipBanGuard, login), tests (`ipban_test.go`, `users_test.go`), `web/src/routes/security/AuditTab.svelte`.
Depends on Task 2 (the table owns the label).

Problem: the stored audit action is derived from the route pattern, detail travels through `c.Locals`, handlers must remember `auditActor`; renaming a route silently rewrites audit history (180-day retention); few labels are asserted.

Do:
1. Make an audit event an explicit value (action, actor, detail) produced through one function; the default label comes from the Task 2 route table, never derived from the pattern string at runtime.
2. Golden test pinning the label of every mutating route (literal list), so changing one is a deliberate edit.
3. Keep the rule that detail is fixed text only; make it enforceable (typed constructor or test) if simple.
4. No change to stored action strings for existing routes (compare against the current derived values before changing anything; the golden list must equal today's output).

## Task 4: List-query module for web list pages

Files: `web/src/routes/sites/SitesList.svelte`, `certificates/CertificatesList.svelte` (~44-50 `go`, `toggleSort`), `users/UsersList.svelte`, `web/src/lib/components/CommandPalette.svelte`, `web/src/lib/page-request.ts`, new `web/src/lib/list-query.ts` (pure) and tests in `web/test/`.

Problem: `go(changes)` (search-param update, drop `page` when anything else changes), sort toggling and the superForm SPA options are copied per page; `td`/`btn` class constants copied ~34 times.

Do:
1. A pure module computing the next URL query from (current URL, changes) with the page-reset rule and sort toggle, unit-tested. A thin runes wrapper only if two pages use it identically.
2. Migrate SitesList and CertificatesList (and UsersList/others only where it is identical). CommandPalette keeps its own only if its semantics differ; say so.
3. Shared table/button class constants into one module where the strings are identical; do not restyle.
4. If sites differs too much (sort, pager), parameterise or leave it and report why.
Verify: `pnpm check && pnpm test && pnpm build`.

## Task 5: dbsocket allowlist vs schema test

Files: `internal/panel/dbsocket/server.go` (panelTables ~20-62), `internal/core/hostdb/migrations`.

Problem: a new table is invisible to the panel until `panelTables` is edited, and tests skip the authorizer, so a miss shows only in production (ip_bans needed it by hand).

Do: add a test that applies all migrations to a temp SQLite DB and lists the tables; assert each table is either in `panelTables` or in an explicit host-only deny list (`isolated_sites`, `owned_resources`, `schema_migrations`, others found), and that the authorizer denies every host-only one. A new table in a migration fails the test until classified. Do NOT auto-generate the allowlist; the explicit list is intentional. No production code change except exporting what the test needs.

## Task 6: Pure update plan

Files: `internal/core/update/update.go` (`Run` ~276-380), `installation.go`, update tests.

Problem: `Run` interleaves branching (pending install, resume, up to date, update available, check-only, dry-run, confirm, install) with UI strings; tests must drive a fake UI to see which branch ran.

Do: first read the existing update tests; if the branch matrix is already table-tested, report that and stop with no code change. Otherwise extract a pure function (pending, assessed release, flags) -> planned action; `Run` executes and prints the plan; keep the Install lock around the install only, the plan function runs outside it. Table-test the matrix. Output text unchanged (golden/UI tests keep passing).
