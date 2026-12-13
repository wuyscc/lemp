# Panel roles, enforced in one place

The panel had several `users` rows but one privilege level. To support more than one person without rewriting every handler later, users now carry a role and the checks live in the auth middleware, not in handlers.

## Decisions

- **Three roles**: `admin`, `operator`, `viewer` (`users.role`, default `admin`, so existing installs keep working).
- **The user is read from the database on every request** (`auth.Service.Session`, `TokenAuth`), so a role change applies at once and sessions carry no claims. All three user queries share `userColumns`, so a new user field is added in one place.
- **A route's access class is declared in one place**: `routeTable` in `internal/panel/server/routes.go`, one entry per `/api/v1` route (public, login step, session-only, admin, allowed to read-only roles, allowed while the password must be changed). The router adds `ipBanGuard`, `sessionOnly` and `requireAdmin` from it, `requireAuth` reads the rest from it, and `TestRouteAccessTable` pins every non-default class. A route missing from the table does not start.
- **Read-only is one rule in `requireAuth`**: a non-writing role may only use GET and HEAD, plus the routes whose class allows it (logout and changing its own password). This sits beside the existing "read" API-token scope check.
- **`requireAdmin`** is the middleware for routes that change the server itself or the panel's users. It guards the timezone, login ban and user management routes, always behind `sessionOnly` (the `admin` class requires `session`).
- **Users are managed in the panel** (`/users`, admins only): create (the new user must change the password at first login), change role, disable or enable, reset password, delete.
- **Last-admin guard**: a change that would leave no enabled admin (demote, disable, delete) is refused (`ErrLastAdmin`, 409 `last_admin`). Each such change is one SQL statement whose `WHERE` checks for another enabled admin, so two admins demoting each other at once cannot both succeed. An admin cannot disable, delete or reset the password of their own account (409 `own_account`); demoting yourself is allowed while another enabled admin exists.
- **Disabled users** (`users.disabled`) keep their row, so audit entries and site ownership still name them. Every user query used for login, sessions, 2FA challenges and API tokens filters them out, so a disabled user cannot log in and their requests fail at once. Disabling also deletes their sessions and login challenges and revokes their API tokens; re-enabling does not bring the tokens back.
- **`sites.owner_id`** records the owning panel user (NULL = admins only). Nothing filters by it yet; the one place to add that later is the site records module (`siteRecords`, `internal/panel/server/site_records.go`). It owns the `sites` table and the panel site mutex (one process-wide mutex for all sites, not the per-domain **Site lifecycle lock**), and each of its reads (by id, by domain, a list or search page, all sites) takes the acting user. In `internal/panel/server` only the backup-job search reads the table around it, joining on the site's domain; the `backups` and `monitoring` packages still query it themselves.

## Not decided yet

- Creating users from the CLI.
- What an operator may do outside sites (certificates, databases, cron, backups) and whether operators only see sites they own.
- API token scopes below the owning user's role.
