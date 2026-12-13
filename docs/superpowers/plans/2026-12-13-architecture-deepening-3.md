# Architecture deepening, round 3 (five candidates)

Spec: the round-3 architecture review (HTML, 2026-12-13). Vocabulary: `codebase-design` skill (module, interface, depth, seam, adapter, leverage, locality). Domain terms: `GLOSSARY.md`; `docs/adr/` is binding.

## Global Constraints

- Behaviour-preserving refactors unless a task says otherwise. No wire-format change unless a task says so. `internal/panel/server/openapi.json` must match routes (`TestOpenAPIMatchesRoutes`); new routes need `routeTable` rows and golden audit entries (see `internal/panel/server/routes.go`, `TestAuditActionLabels`); new panel tables need `dbsocket` classification (`TestEverySchemaTableIsClassified`).
- Before every commit: `go build ./... && go vet ./... && go test ./...`, `go run honnef.co/go/tools/cmd/staticcheck@latest ./...` (clean), and for web changes `cd web && pnpm check && pnpm test && pnpm build`. `gofmt -l` clean on touched files (`internal/panel/helper/rpc/validate.go` is a pre-existing exception: fix it only if trivial, in its own commit).
- Replace, don't layer: delete tests that only covered shallow pieces and test through the new interface; no dead wrappers; no seam without two adapters.
- Commits follow AGENTS.md (Conventional Commits, lowercase), trailer `Co-Authored-By: Claude Sonnet 5.5 <noreply@anthropic.com>`. Never tag, never touch `.claude/`, work only in this worktree, do not push or merge.
- Mutation-check every new guard test (break the thing, see it fail) and say so in the report.
- Alias in web is `#lib/...`. ADR 0001 locking rules apply to any helper change.

## Task 1: One description of each API contract

Files: `internal/panel/server/sites.go` (`Site`, `siteReq` ~28-110) and the other DTO structs in `internal/panel/server/*.go`, `internal/panel/server/openapi.json`, `openapi_test.go`, `web/src/lib/api/*.ts`, `web/src/lib/schemas/*.ts`, `web/test/`.

Problem: one concept (a request/response shape) is hand-kept in four places (Go DTO, openapi schema, web type, zod schema); the only cross-check compares method+path. Known drift: Go `Site` serialises `user` and `dir` which the spec's `Site` lacks; `SiteRequest` lacks `user` which `siteReq` accepts; the web `Site` type lacks `snippets`; `web/src/lib/schemas/auth.ts` has a stale comment pointing at `internal/server/auth.go`.

Do:
1. Add a reflection test in `internal/panel/server` that, for every operation in openapi.json whose request or response schema names a Go DTO, compares the schema's property names (and required lists where the Go side has `validate:"required"`) with the Go struct's `json` tags. Establish the operation -> Go type mapping explicitly in ONE table in the test (literal rows; exhaustive over operations that have bodies, so a new body without a row fails). Where a struct embeds or wraps (`api.OK` envelope), unwrap as the existing tests do.
2. Fix the real drift the test finds in openapi.json (add missing properties with correct types) and make the web types/zod schemas match the spec for the sites area at minimum; for other areas fix what the test reveals, keep each change minimal and list anything left as a known-gap in the report.
3. Web side: add a node test that checks web API types against the spec where cheap (e.g. a script-free check that every property in the spec's schema for a name exists in the TS interface text), or document that the web is verified by `pnpm check` only if not cheap.
4. Fix the stale comment in `web/src/lib/schemas/auth.ts`.
5. Do not generate code and do not rewrite openapi.json wholesale (it is served to clients); only add/correct properties.

## Task 2: Confirmed config change (restart, verify, roll back) as one module

Files: `internal/core/tune/apply.go` (`Applier.DB` ~96-133), `internal/core/stack/db/network.go` (`ApplyNetwork` ~246-295, `RollbackRestartTimeout`), `internal/panel/helper/dbnetwork.go` (~130-165), `internal/core/txn/txn.go`.

Problem: two modules hand-roll lock, mkdir, Txn.Begin, write, restart, probe the live server, on failure Rollback then restart again with `WithoutCancel`. They diverged: `ApplyNetwork` bounds the rollback restart (120s), `tune.DB` does it unbounded and (verify) does not take the config lock; one uses raw `systemctl restart`, the other the helper runner.

Do:
1. Verify the divergences from the code (does `meow tune` take `Txn.Lock`? how does the helper's `db.network_set` hold it? ADR 0001 rule C: `WithoutCancel` keeps the lock token).
2. Extract one narrow module (suggested home: `internal/core/stack/db` or `internal/core/txn`, wherever both callers can import without cycles; check depguard rules in `.golangci`/CI depguard job) that owns: snapshot via Txn, write, restart, probe (probe func returns whether the live server took the setting), rollback + bounded rollback restart, error joining ("restoring it failed: ..."). Callers inject the file contents, the restart func and the probe func. Keep it narrow: do not try to absorb the other 20 `Txn.Rollback` sites.
3. Both `tune.DB` and `ApplyNetwork` use it. This intentionally fixes tune's unbounded rollback restart and missing lock (if confirmed): call this out as a behaviour change in the report and in a test.
4. Tests through the new interface: success, restart failure, probe mismatch, rollback restart timeout reported honestly, file mode preserved, lock held across the whole sequence. Delete tests that only covered the old inline copies, keep the behavioural ones that still pass unchanged in meaning.
5. ADR 0001: add a sentence if the module becomes the place that rule C is implemented for DB config.

## Task 3: Database registry module out of the HTTP package

Files: `internal/panel/server/dbregistry.go` (631 lines), `dbadopt.go`, `dbdelete.go`, `databases.go`, and tests (`dbadopt_test.go`, `dbdelete_test.go`, others touching the registry).

Problem: reconcile, adopt, import of owned objects, two-phase deletion (`registryDeletionState`) and grant resolution live in package `server` and return `api.Err` values (`dbNotFound`, `dbHelperErr`) directly, so tests need fiber and the CLI (`internal/cli/db.go`) cannot reuse the logic.

Do:
1. Inventory what in these files is domain logic versus HTTP shaping (the explorer counted only ~19 `api.`/`fiber.` references).
2. Move the domain logic into a database-registry module with its own error kinds (mirror what `site_records.go` / `siteRecords` did for sites; the new module may stay in package `server` as a file group with an HTTP-free interface, or move to its own package if the dependencies allow (it uses the sqlite store and `rpc.Client`): choose the smaller honest option and justify). Handlers become thin adapters translating error kinds to `api.Err`.
3. Behaviour unchanged: same HTTP statuses, codes and messages (existing HTTP tests keep passing unchanged). Do not change the CLI in this task unless a reuse is trivial and safe; note it as a follow-up otherwise.
4. Tests: add interface-level tests for the registry module with a temp SQLite and fake helper (adopt, resume of the two-phase delete, sync, grants), without fiber.
5. Update GLOSSARY if you introduce a domain term. Respect the locking rules (ADR 0001) and the existing dbsocket table classification.

## Task 4: One mapping table for helper errors (after Task 3)

Files: `internal/panel/server/helper_err.go` (`helperErr`, `asyncJobErr`, `busyErr` ~46-128), `certs.go` (`certErr`), `files.go` (`fileErr`), `nginx.go` (`nginxErr`), `logs.go` (`logErr`), `cron.go` (`cronErr`), `dbnetwork.go` (`remoteAccessErr`), the db registry error adapter from Task 3, `security.go` (`secondFactorErr`), `internal/panel/helper/rpc/protocol.go` (codes).

Problem: eight per-feature mappers on top of `helperErr`; the same `rpc.Code*` gets different public codes/messages in different mappers (`CodeNotFound` six messages; `CodeConflict` is `vhost_conflict` in one and `conflict` in another). Several differences are intentional.

Do:
1. Tabulate (in the report) every (mapper, code) -> (status, public code, message) from the code as it is now, and mark each divergence as intentional or accidental by reading the callers and web consumers (the web branches on public codes: grep `web/src` for them before changing any).
2. Introduce one table keyed by (feature context, rpc code) -> (status, public code, message), with a shared default per code, and make each mapper use it. Public codes and statuses that the web or API clients depend on MUST NOT change; accidental message-only differences may be unified only when no code/test depends on them. Every behaviour change must be listed in the report.
3. Add a test that every `rpc.Code*` constant in `protocol.go` is either in the shared table or in an explicit "falls through to the generic helper error" list (exhaustive both ways, like `TestActionPolicyTable`), and a table test pinning the current (context, code) results (literal rows) so future edits are deliberate.
4. If after step 1 the honest finding is that the divergences are all intentional and the table would only move the cases, still add the exhaustive code test and make the smallest consolidation that removes true duplicates; say so.

## Task 5: Web async-action runner

Files: `web/src/routes/certificates/CertificatesList.svelte` (~139-153 `act`), `web/src/routes/sites/[id]/SnippetsTab.svelte` (~70-80 `run`), `web/src/routes/services/ServicesList.svelte` (~28-42 `run`), `web/src/lib/components/ImportSites.svelte` (~23), `web/src/lib/errors.ts`, and other places with the same `busy = true; try { await api } catch { requestError } finally { busy = false }; invalidateAll()` shape (grep).

Problem: the sequence is hand-copied (27 busy flags, 59 `requestError` calls, 31 `invalidateAll` files) and the copies differ: Certificates invalidates only on success and closes the dialog; Services toasts on error but invalidates even after failure; Snippets neither toasts nor invalidates. Whether to refresh after failure looks accidental.

Do:
1. Add a small tested action-runner in `web/src/lib/` (pure core in `.ts` unit-tested in `web/test/`, thin Svelte-runes wrapper only if two pages use it identically) owning: busy state, error capture/format via `requestError`, optional success toast, optional `onSuccess` (e.g. close dialog), and an explicit invalidate policy (`'success'` default; `'always'` where a failed action can still change server state, e.g. long jobs; justify each use).
2. Migrate Certificates, Services, Snippets and ImportSites, plus others only where the shape is identical (list in the report what was migrated and what was left and why). Keep UI behaviour the same except where the old behaviour was clearly accidental: list every such change in the report.
3. Superform pages keep `formError`/`applyApiError`; do not touch them.
4. Verify: `pnpm check && pnpm test && pnpm build`.
