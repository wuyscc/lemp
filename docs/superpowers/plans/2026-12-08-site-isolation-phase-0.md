# Site isolation, phase 0: fix today's per-user bugs

**Spec:** docs/superpowers/specs/2026-12-08-site-isolation-design.md

**Goal:** the per-site users that already exist keep working. No layout change.

**Constraints:** test first; `go test ./...` passes; vhost goldens unchanged.

## Task 1: unique site users (CLI)
- `Add` must not reuse the user of another site (`a-b.com` / `a.b.com`): fall back to a hashed name.
- `Remove` must not delete a user another site still uses.
- A site's user is the `user =` line of its pool (installer or panel naming), else `SiteUser(domain)`.

## Task 2: `meow site fix` keeps the site user (CLI)
- After resetting modes, a site whose pool runs as `site_*` is chowned back to `site_*:<web>`.

## Task 3: panel saves keep the site user and leave one pool (helper)
- Panel pool runs as the site's existing `site_*` user (pool file, else owner of the site folder), listening for the web user; its session dir belongs to that user.
- Panel pool section is `[lemp-<domain>]`, so it can coexist with the installer pool until the vhost is switched.
- Once the panel vhost is written (or deleted), the installer pool for the domain is removed.

## Deferred
- Path resolver and registry: phase 1 (nothing to resolve before the registry).
- `useradd` under the helper sandbox: phase 2.
