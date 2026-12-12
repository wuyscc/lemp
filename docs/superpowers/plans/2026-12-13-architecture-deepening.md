# Architecture deepening (five candidates)

Spec: the architecture review (HTML, 2026-12-13) summarised below; the vocabulary is the `codebase-design` skill: module, interface, depth, seam, adapter, leverage, locality. Domain terms come from `GLOSSARY.md`; decisions in `docs/adr/` are binding unless a task says to correct one.

## Global Constraints

- Behaviour-preserving refactors. No API, wire-format, SQL schema or CLI-flag changes unless a task says so. `internal/panel/server/openapi.json` must still match routes (`go test ./internal/panel/server -run OpenAPI`).
- `go test ./...` and `cd web && pnpm check && pnpm test` pass after every task. Run `gofmt -l` on files you touch.
- Replace, don't layer: when behaviour moves behind a new interface, delete the old tests that only covered the shallow pieces, and test through the new interface. Do not leave dead wrappers.
- Do not introduce a seam unless two adapters exist (e.g. production and a test fake). One adapter is a hypothetical seam.
- Commits follow AGENTS.md (Conventional Commits, `refactor(<scope>): ...`, lowercase summary), one logical change per commit, and end with the line `Co-Authored-By: Claude Sonnet 5.5 <noreply@anthropic.com>`. Never create tags. Never touch `.claude/`.
- Work only in this worktree. Do not push or merge.

## Task 1: One module owns site records (panel server)

Files: `internal/panel/server/sites.go`, `site_lifecycle.go`, `site_creations.go`, `app_site_creations.go`, `site_https.go`, `site_https_requests.go`, `snippetstate.go`, `files.go`, `cron.go`, `search.go`, `dbregistry.go`, `steps.go`, and their tests.

Problem: `sites.get` (sites.go ~158) takes only an id and about 10 callers bypass it with their own `FROM sites` / `UPDATE sites` SQL and reach into `sites.db` and `sites.mu`. ADR 0002 claims the loader is the one place to add per-owner access; that is false today.

Do:
1. Inventory every direct read/write of the `sites` table and every use of `sites.mu`/`sites.db` outside `sites.go`.
2. Move them behind one site-records module in `internal/panel/server` (a small set of methods: read by id/domain, list/search, create/update/delete record, mutate-under-lock). Callers use it; none touches the table or the mutex directly afterwards. Keep the `mutate`/`stepPlan` rollback machinery in `steps.go` working through it.
3. The module's read methods must take the acting user (`*auth.User`, nil allowed meaning "system/internal") so owner filtering can be added in one place later. Do NOT implement owner filtering now and do not change behaviour: every user still sees every site.
4. Rewrite the sentence in `docs/adr/0002-roles.md` about the loader so it is true (name the new module). Add a GLOSSARY.md entry only if you introduce a domain term.
5. Tests: existing HTTP-level tests must still pass. Add focused tests for the new module's interface (find, list/search, mutate rollback, nil vs real user) using a temp store.

Done when: `grep -rn "FROM sites\|UPDATE sites\|INSERT INTO sites\|DELETE FROM sites" internal/panel/server --include=*.go` (excluding `_test.go`) hits only the new module's file(s), and `sites.mu` is not referenced outside it.

## Task 2: One module decides the www alias end to end

Files: `internal/core/wwwalias/wwwalias.go`, `internal/core/stack/site/manage.go` (serverNames), `internal/core/stack/certbot/certbot.go` (includeWWW), `internal/panel/helper/sites.go` (renderVhost, writeVhostSteps), `internal/panel/helper/certs.go`, `internal/panel/helper/vhosts.go`, `internal/panel/server/sites.go` (readWWW, wwwNotice, setWWW, build default), `site_lifecycle.go`, `web/src/lib/www.ts` and `web/test/www.test.mjs`.

Problem: `wwwalias.Decide` is pure, but five callers each build the `Request`, decide whether to fetch DNS, apply the `Decision`, and build the `server_name` string and notice their own way.

Do:
1. Deepen `internal/core/wwwalias` so a caller hands it the facts it has (phase, explicit choice, vhost names, cert names, a DNS lookup function) and gets back what to serve, the `server_name` names string, whether it was skipped and the notice. The module, not each caller, decides when DNS is needed.
2. Replace the duplicated assembly in the callers listed above. The two `server_name` string builders collapse into the module's.
3. Behaviour is unchanged, including: new site default off (just shipped: panel `build()` sets www false when unset; CLI defaults off), re-enable keeps www unless the lookup says missing, certificate request drops an alias with no DNS and records `www_skipped`.
4. Web: derive nothing new; only remove duplication that the existing `/system/rules` mechanism can carry, if that is simple. If not simple, leave `www.ts` and say so in the report.
5. Update the GLOSSARY.md "www alias" entry to match reality (record is the vhost; panel reads it through the helper), and mention that new sites default to off.
6. Tests: keep the existing server/helper/core tests green; add table tests on the module's interface covering every phase.

Done when each caller no longer constructs a `wwwalias.Request` field-by-field plus a separate `server_name` string.

## Task 3: A helper action is one declaration

Files: `internal/panel/helper/rpc/protocol.go`, `rpc/client.go`, `internal/panel/helper/server.go`, `backup.go` (longRunning, networkOnly maps), `locks.go` (domainLocked), `locks_test.go`, `actions_registry_test.go`, and every handler registration.

Problem: an action's handler, site-lock policy, mutex policy (`networkOnly`/`longRunning`) and timeout are separate tables keyed by action name, found only by a failing test.

Do:
1. Introduce one declaration per action in the helper that carries handler, site-lock decision, mutex policy and timeout. `Handle` reads policy from it. The wire constants in `rpc` stay as they are (the panel imports them).
2. Delete the separate tables and have `TestLockDecisionForEveryAction` / `actions_registry_test.go` check the new declarations (every `rpc.Action*` constant has exactly one declaration; every declaration states its lock decision). Preserve the existing reasons text for each decision.
3. ADR 0001's wait-time rules must still hold exactly (read the ADR). Add a test that ties the timeout/mutex policy of representative actions (a long-running one, a network-only one, a site-locked one) to ADR 0001.
4. Do not change `rpc/client.go` wrappers beyond what compiles.

Done when no per-action policy map is keyed by action name outside the declaration, and all helper tests pass.

## Task 4: One module renders vhost and pool for the CLI and the panel

Files: `internal/core/stack/site/manage.go`, `vhost_panel.go`, `isolated.go`, `serving.go`, `internal/panel/helper/sites.go`, `site_serving.go`, `site_account.go`, templates under `templates/`, golden files under `internal/panel/helper/testdata/golden/`.

Problem: the CLI renders with `m.renderVhost` and templates; the panel with `site.RenderPanelVhost`. Both rebuild the same facts (socket path, pool file, ini pairs, www names, snippets, auth). The helper also re-wraps `sockPath`, `poolFile`, `iniPairs`.

Do:
1. Make one module in `internal/core/stack/site` render the vhost and the pool from one description of the site; the CLI and the panel supply their own facts (two adapters, so the seam is real).
2. Remove the re-wrapping helpers in `helper/sites.go` that become redundant.
3. Add a test that, for the same inputs, the CLI path and the panel path produce byte-identical vhost and pool output (per distro golden files where they already exist). If they legitimately differ today, record each difference in the report and keep behaviour as it is today; do not silently change either output.
4. Existing golden files must not change unless the report explains why.

Done when there is a single render implementation per artifact and the parity test passes.

## Task 5: Name the three resumable site jobs; deepen only what is provably shared

Files: `internal/panel/server/site_creations.go`, `app_site_creations.go`, `site_https.go`, `site_https_requests.go`, `steps.go`, GLOSSARY.md, new `docs/adr/0003-*.md` if warranted.

Problem: creation, app install and HTTPS setup are three resumable job machines (tables `site_creations`, `app_site_creations`, `site_https_setup`) with separate polling loops, glued by `attachInstalled` and `linkLegacySite`; "attempt", "job" and "request" are used for similar ideas.

Constraints for this task: NO schema changes and no data migration (live tables). Behaviour-preserving.

Do:
1. Read the five files and decide, with evidence, which recovery/polling logic is genuinely shared. Write the decision into the report.
2. If a clear shared piece exists (e.g. claim-and-run loop, crash-recovery step), move it behind one interface used by at least two of the machines (replace, don't layer), with a test that injects a failure at a step and checks recovery.
3. If `processLegacyJobs`/`linkLegacySite` are provably dead for any state the current code can write (check migrations 015, 017), remove them; otherwise leave them and say why.
4. Add GLOSSARY.md entries naming the resumable concepts as they exist after your change (use the codebase's existing terms where possible).
5. If nothing is safely shareable, do only item 4 plus an ADR `docs/adr/0003-site-jobs.md` recording why the three machines stay separate. That outcome is acceptable and must be reported as such.
