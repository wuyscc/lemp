# Three resumable site jobs, kept separate

The panel records three kinds of site work so it can finish them after a lost helper reply or a panel restart: a direct **Creation attempt** (`site_creations`), an **Application site creation** (`app_site_creations`) and an **HTTPS setup request** (`site_https_setup`). They look alike (a table, a state, a worker that retries), so we checked whether one claim-and-run loop or one crash-recovery step could serve all three. It cannot without hiding real differences, so each keeps its own table and recovery. The two creation kinds already share one module, `siteCreations`.

## What is already shared

- **Reservation and registration** (`siteCreations.reserve` and `complete`, `internal/panel/server/site_creations.go`) serve both creation kinds. `reserve` checks the domain against `sites`, pending application creations and, for an application install, direct reservations, all in one transaction. `complete` inserts the site and, when HTTPS was asked for, queues its HTTPS setup request in the same transaction. That transaction is the only hand-off between creation and HTTPS.
- **Direct host preparation** (`site.prepare_creation`) holds one Site lifecycle lock across account preparation, optional database provisioning and Serving configuration. The helper compensates for confirmed failure when this call prepared a fresh account. Retirement verifies serving cleanup before dropping the database created by that attempt. Recovery keeps the existing attempt and host identity if the reply is lost.

## Why the rest stays apart

"Panel site mutex" below is the panel's one process-wide mutex in `siteRecords` (`internal/panel/server/site_records.go`), which covers all sites. It is not the per-domain **Site lifecycle lock** of [ADR 0001](0001-locking.md).

| | Direct creation attempt | Application site creation | HTTPS setup request |
|---|---|---|---|
| Who resumes it | the operator, by sending the same request again | the background worker, every 2s | the background worker, every 2s |
| Durable state | `domain → creation_key`, nothing else | job id, key, tool, start time, `pending/ready/failed` | phase, email, generation, www-skipped flag |
| Evidence used to recover | keyed host preparation reuses the account and any completed database, then reconciles Serving configuration | helper job list (`ToolsList`, fetched once per pass), then the vhost scan `ScanAppSite(domain, key)`, then 35-minute expiry | phase plus the site's SSL flag (`activating` with SSL on means done), then `CertGet` |
| Lock | panel site mutex across the whole request | panel site mutex per job | no lock while issuing; panel site mutex only for activation |
| Guard against stale work | the reservation row | `state = 'pending'` in `complete` and `failApp` | `id = ? AND generation = ?` on every write (`errHTTPSJobGone`) |
| Ends with | `complete` deletes the reservation | `complete` marks `ready` | `setPhase` to `ready` or `failed` |

A shared "claim pending, run each, record the outcome" interface would need parameters for the source query, a per-pass prefetch, the lock scope, which errors to ignore and the completion write. That interface is as large as the code it would hide (shallow), and each machine would still keep all of its own recovery code. Nothing is claimed either: one panel process runs each worker, and rows are picked by state.

The only identical code is the polling loop (`siteCreations.runApps` and `httpsSetup.run`: run, log the error unless shutting down, wait 2s). Taking it out would remove about ten lines from each of two callers and hide nothing, and the package's other loops (`RunRenewer`, `RunAuditPruner`) differ in how they log. We left it.

## Legacy HTTPS requests stay

`processLegacyJobs` and `linkLegacySite` handle `site_https_setup` rows in `waiting_for_app` with a `tool_job` and no site. Current code never writes such a row: `enqueueHTTPS` is called only with a site id (`complete`, `queueForSite`). Releases before `017_app_site_creations` wrote them for every application install that asked for HTTPS (`queueForTool`). Neither migration 017 nor any later one converts or deletes them, so an upgraded host can still hold one, for example when the install was still running during the upgrade. Removing the code would leave such a row waiting forever, and its tool status would never move on. We keep it until a migration resolves those rows. Removing `processLegacyJobs`, `linkLegacySite` and the `siteID == nil` branch of `enqueueHTTPS` is blocked on a migration that resolves or fails every remaining `waiting_for_app` row.

## Consequences

- A change to how one job recovers stays in its own file and its own tests (`app_site_creations_test.go`, `site_https_test.go`, `steps_test.go`).
- A fourth resumable job should first try `siteCreations.reserve`/`complete` (for creations) or the generation guard (for long-running work). It should add a shared worker only when two jobs need the same lock scope and the same completion write.
- **Revisit when** two jobs need the same lock scope and the same completion write: then a shared worker is justified.
