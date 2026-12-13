# Contract with the installer (`../init`, the `meow` CLI)

The panel adopts the installer's layout: sites made by either tool appear in both and neither rewrites the other's files silently. This file is what the panel relies on. Source of truth is `../init` (`modules/vhost.sh`, `site.sh`, `certbot.sh`, `phpcfg.sh`, `phpini.sh`, `nginx.sh`, `lib/state.sh`); the installer is read-only for panel work.

## Paths and who owns them

| Path | Owner | Notes |
|---|---|---|
| `/etc/lemp/env.json` | installer writes, panel reads | `family os nginx_conf_dir web_user php[] db` |
| `/etc/meow-lemp/state` | installer | `key=value`: `installed version acme_email`. The helper reads only `acme_email` (default Let's Encrypt contact) |
| `<nginx>/conf.d/DOMAIN.conf` | **both**, see below | the only vhost location nginx.org's `nginx.conf` includes (`conf.d/*.conf`). `<nginx>` is `nginx_conf_dir` (`/etc/nginx` on both families) |
| `<nginx>/conf.d/snippets/meow-php.conf` | installer (`meow php set`) | `client_max_body_size`, `fastcgi_read_timeout`; not loaded alone. Panel PHP vhosts `include` it when it exists |
| `<nginx>/.htpasswd-pma`, `.htpasswd-panel` | installer | the panel's per-site basic auth is separate: `<nginx>/lemp-htpasswd/DOMAIN` (panel-owned) |
| `/meow/DOMAIN/public_html/` ("code"), `/meow/DOMAIN/` ("home") | created by whoever adds the site | `meow site add` creates the site user and `/meow/DOMAIN/public_html`; the panel keeps `Root` relative to `public_html` (default blank) |
| `/etc/letsencrypt/` | certbot | `live/DOMAIN/{fullchain,privkey}.pem` (symlinks into `archive/`), `renewal/`, `renewal-hooks/deploy/meow-lemp-nginx.sh` |
| PHP ini `99-lemp.ini` (install), `99-meow-user.ini` (`meow php set`), `98-lemp-tuning.ini` | installer | the panel's `/php` page writes `zz-meow-panel.ini`, which loads last and therefore wins over `meow php set` for the keys both set |
| PHP-FPM pools | installer: the distro's shared `www` pool (`distro_php_sock`) | panel: one pool per site `lemp-DOMAIN.conf` with socket `<sock_dir>/lemp-DOMAIN-phpNN.sock` |
| `/var/lib/lemp/meow-db/state.db`, `<nginx>/lemp-certs/`, `/var/lib/lemp/*` | CLI, helper, panel | site isolation, uploaded certificates, sessions, DB ownership |

## Vhost file format (`conf.d/DOMAIN.conf`)

Defined by `modules/vhost.sh`; "ours" means line 1 starts with `# meow-lemp:`:

```
# meow-lemp: type=TYPE php=VER|-        line 1, key=value words in any order; php=- when no PHP
# root: BASE                            site base dir (absent in very old vhosts)
<nginx config>
```

- `TYPE` is one of `php static wordpress laravel` (`SITE_TYPES`), or `panel` for the panel's own vhost (`meow panel install`). `vhost_get` reads only line 1 and the `# root:` line, and stops at the first non-comment line, so extra comment lines in the header are ignored by the installer.
- The installer renders vhosts from `templates/vhost-TYPE.conf`: `listen 80;` (IPv4 only), `server_name DOMAIN www.DOMAIN;`, `root BASE/public;`, logs `/var/log/nginx/DOMAIN.{access,error}.log`, `include conf.d/snippets/meow-php.conf;` and `fastcgi_pass unix:<distro sock>`.
- The installer edits vhosts in place: `meow ssl` (certbot `--nginx` adds `listen 443 ssl`, `ssl_certificate` lines marked `# managed by Certbot`, a redirect block), `meow pma` (`include` of a pma snippet), `meow php set` (adds the snippet include, drops `client_max_body_size`/`fastcgi_read_timeout` lines), `meow site remove` (deletes the file, and the snippet files the panel wrote for the site: `conf.d/snippets/<domain>--*.conf` that carry the `# meow-snippet:` header).

### What the panel writes

Panel-rendered vhosts keep the installer's header and add one comment line the installer ignores:

```
# meow-lemp: type=php php=8.3
# root: /var/www/example.com
# managed-by: meow-meow-panel; saving the site in the panel overwrites this file
server { ... }
```

- `type` is `php` or `static`; when the panel replaces an installer vhost it keeps that vhost's type (`wordpress`, `laravel`) and its `www.DOMAIN` alias. New panel sites have no `www` alias.
- `meow site list`, `meow ssl DOMAIN`, `meow pma`, `meow php set` and `meow site remove` all treat these files as theirs (header present) and work. Caveat: edits those commands make to a panel vhost (`meow pma` include, certbot's `--nginx` edits) are replaced the next time the site is saved in the panel. The panel keeps HTTPS (its `ssl` flag, set on import) but not the pma include.
- `meow site add DOMAIN` refuses if the file exists, so it never overwrites a panel site.

### Ownership rules (helper enforced)

| Existing `conf.d/DOMAIN.conf` | `nginx.write_vhost` / `nginx.delete_vhost` |
|---|---|
| absent | write |
| has `# managed-by: meow-meow-panel` | write / delete |
| has `# managed-by: meow-meow-panel; user-edited` | write refused (`conflict`, also with `adopt`) unless the request has `reset_edited` (the user chose "reset to template"); delete allowed |
| installer header, no panel marker | refused (`conflict`, HTTP 409 `vhost_conflict`) unless the request has `adopt` (set by the panel only for sites the user imported and that were not yet saved) |
| anything else (no `# meow-lemp:` line 1) | always refused |

The `user-edited` mark is set by `nginx.file.save` (the raw editor) when the file it saves was panel-managed: the editor replaces the managed line with `# managed-by: meow-meow-panel; user-edited`, so a later site save in the panel does not overwrite the hand edits. The installer ignores the line like the other header comments. The editor also keeps the `# meow-lemp:` header of a managed file (it refuses a save that drops it). Installer vhosts edited through the editor stay installer vhosts (no mark). `nginx.file.*` reads and writes only `conf.d/*.conf` and `conf.d/snippets/*.conf` (not `00-lemp.conf`, not the panel's own `type=panel` vhost), at most 1 MiB, never through a symlink, and tests the result in a copy of the nginx tree (`nginx -t -c`) before touching the live file.

Apart from that editor, the panel never touches other files in `conf.d` (`00-lemp.conf`, snippets, the panel's own `type=panel` vhost). The panel's `nginx -t` + reload + rollback behaviour is unchanged.

## Import (`site.scan`, `GET /sites/importable`, `POST /sites/import`)

`site.scan` is read-only: every `conf.d/DOMAIN.conf` with the installer header, a site type, no panel marker, and a registered isolated site in the shared SQLite isolation registry. A site is importable when its document root is inside `/meow/DOMAIN/public_html` and its PHP version is installed.

Importing creates a `sites` row (PHP version, document root, HTTPS flag from `listen 443 ssl`) with `imported = 1` and writes nothing. The installer's vhost keeps working as is, on the installer's shared FPM pool. Redirects, basic auth and custom directives are not parsed. The first save re-renders the vhost in the panel format with a per-site pool: custom nginx directives, redirects and basic auth of the installer's vhost are replaced (no merging; the UI warns before). A failed first save leaves the installer's vhost in place. Deleting or disabling an imported site removes its vhost, like `meow site remove`.

## Certificates

One ACME client, one renewal mechanism: **certbot**.

- Issue: `certbot certonly --webroot -w <docroot of the vhost> --cert-name DOMAIN -d DOMAIN --non-interactive --agree-tos --keep-until-expiring --config-dir /etc/letsencrypt -m EMAIL` (argv, no shell), plus `-d www.DOMAIN` (and `--expand` when the current certificate lacks it) when the vhost's `server_name` lists www. When www.DOMAIN has no DNS record (NXDOMAIN or no address), the helper first removes it from the vhost's `server_name` in a serving transaction (nginx -t, reload, rollback; outside certbot's run), issues for DOMAIN only, and reports `www_skipped`. A lookup that fails for another reason keeps www. The contact is the request's email, else `acme_email` from the state file, else `--register-unsafely-without-email`. The helper writes the installer's deploy hook (`renewal-hooks/deploy/meow-lemp-nginx.sh`, same content as `meow ssl`) when missing, so renewals reload nginx. The webroot is the doc root: both the panel's vhost (a `location ^~ /.well-known/acme-challenge/` before any redirect or auth) and the installer's vhosts serve `.well-known` from it.
- Renew: certbot's own timer (enabled by `meow ssl`) is the primary path. The panel's daily scheduler also runs `certbot renew --cert-name DOMAIN` for certificates within 30 days of expiry (certbot's own window); certbot serialises runs with its lock, and a second run finds nothing due.
- Read: panel lists `/etc/letsencrypt/live/*/fullchain.pem` (read-only parse, source `acme`) including certificates made by `meow ssl`, plus uploaded ones (source `custom`, `<nginx>/lemp-certs/DOMAIN/`). At most one certificate per domain: issuing is refused while an uploaded one exists and uploading while a certbot one exists. Removing a certbot certificate runs `certbot delete --cert-name`; both removals are refused while the vhost still references the files.
- Vhosts reference `/etc/letsencrypt/live/DOMAIN/` for certbot certificates (same paths certbot's nginx plugin writes), `lemp-certs` for uploaded ones. The sites API has an `ssl` flag; HTTPS needs an installed certificate (422 `no_certificate`).
- certbot must be installed. It is installed only by `meow ssl` (`distro_certbot_install`); without it issuing fails with 422 `certbot_missing`. Panel-side install was left out on purpose (distro package logic lives in `../init`).
- Renewal after the doc root changes needs a re-issue: certbot remembers the webroot path.

## Tools (`tools.run`)

The helper runs `meow` as root for the Tools page: `<meow-bin> <argv...>` with `meow-bin` = `/opt/meow-lemp/meow` (helper flag `-meow-bin`; `install.sh` links `/usr/local/bin/meow` to it). argv only, working dir inherited, environment exactly `PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin`, `HOME=/root`, `LC_ALL=C`, `NO_COLOR=1`, `MEOW_YES=1` plus the per-tool variables below. stdin is empty. meow runs in its own process group, which is killed on timeout (30 min) or helper shutdown.

| tool id | argv after `meow` | extra env | vhost `DOMAIN.conf` |
|---|---|---|---|
| `wp_install` | `wp install DOMAIN [--php VER] [--pma]` | `MEOW_WP_ADMIN_USER`, `_EMAIL`, `_PASSWORD`, `MEOW_WP_TITLE` only when the admin form is filled in | must not exist |
| `laravel_new` | `laravel new DOMAIN [--php VER] [--db] [--pma]` | | must not exist |
| `pma_install` | `pma install` | | |
| `pma_attach` | `pma attach DOMAIN` | | must exist |
| `pma_remove` | `pma remove` | `MEOW_REMOVE=y` (its prompt defaults to no, and `MEOW_YES` takes the default) | |
| `composer_install` | `composer install` | | |
| `php_set` | `php set KEY=VALUE... [--php VER]` (keys sorted) | | |
| `php_show` | `php show [--php VER]` | | |
| `tune_show` | `tune --show` | | |
| `status`, `verify`, `versions` | `status`, `verify`, `versions` | | |

- `wp install` and `laravel new` are `site add` and refuse an existing `conf.d/DOMAIN.conf`, so a panel-created vhost would make them fail. The helper checks the file first (409 `site_exists`), the UI never creates the vhost for these presets, and the finished site is adopted through `site.scan` / `POST /sites/import` (nginx config untouched).
- Validation mirrors meow: domain as the panel's, PHP version must be in `env.json`, `php_set` keys are `PHPCFG_KEYS` and values follow `phpcfg_valid` (sizes `[0-9]+[KMG]`, integers, `On`/`Off`, `date.timezone`, `error_reporting`). The WordPress admin user, email, password (8-128 printable characters) and title are checked by the helper; the password goes through the environment, not argv, and is masked in the captured output.
- Prompts: with `MEOW_YES=1` meow takes every default. `wp core install` only runs when `MEOW_WP_ADMIN_USER` is set; without `MEOW_WP_ADMIN_PASSWORD` meow generates a password. The Laravel scheduler cron prompt takes its default (no).
- Credentials: meow appends `key=value` lines to `/root/.meow-lemp/credentials` (`lib/creds.sh`, mode 0600). After a successful job the helper reads only the bytes appended since the job started, and only these keys: `<d>_db_name|_db_user|_db_password` (`d` = the domain with every non-alphanumeric replaced by `_`, from `site_db_create`) for `wp_install` and `laravel_new --db`, `wp_<d>_admin_password` for a generated WordPress admin password, `pma_htpasswd_user|_password` for `pma_install`. They are returned once by `tools.status` (and masked in the output), never stored by the panel. The file must be a regular file owned by the helper's uid with no group/other access, otherwise nothing is read.
- Output: meow's stdout and stderr, split on newline and carriage return, ANSI removed, at most the last 256 KiB per job, 20 jobs, memory only. Jobs are lost on helper restart. Exit state is `ok` (exit 0), `failed`, or `timeout`.

## Needs a change in `../init` (not done here)

0. (Done in ../init: `templates/panel/meow-helper.service` no longer sets `ProtectHome=yes`, which hid `/root` and stopped Tools jobs writing meow's credentials; it now matches `deploy/meow-helper.service`.) `meow panel install` needs no new flag: the helper default for `-meow-bin` is `/opt/meow-lemp/meow`.

1. Optional: install certbot and enable its timer at install time (or a `meow ssl --issue-only`/`meow certbot install` entry point), so the panel can issue on a host where `meow ssl` was never run.
2. Optional: `meow pma` could re-add its include after a panel save (or the panel can later preserve `include .../snippets/pma*.conf;` lines); today a panel save drops it.
3. Optional: `meow site list` could show `managed-by` so users see which sites the panel re-renders.
4. Optional: `wp core install` passes `--admin_password=...` on wp-cli's argv, visible in `ps` for the seconds it runs.
5. Optional: a non-interactive flag for `meow pma remove` (today the panel presets `MEOW_REMOVE=y`) and for the Laravel cron prompt (`MEOW_LARAVEL_CRON=y` works, the panel does not pass it).
