# VM test checklist

Apart from the container checks in "Real-server checks" (nginx config staging, snippets and the DB module against real servers), nothing in the panel has run on real Linux yet; every numbered item below is currently covered only by fakes or a macOS dev stack. Run this on a **throwaway** server, one per family if possible: Debian/Ubuntu and Rocky/Alma (SELinux on). Ordered by risk: stop at the first section that fails, because later ones depend on it.

Prerequisites: a public IP, a domain whose A record points at the VM (for HTTPS and certificates), a second throwaway domain for a site, root SSH. For backups: an S3-compatible bucket (or local MinIO) and an SFTP account you can destroy.

Legend: **expect** = what a pass looks like. If it fails, note the exact output and the journal (`journalctl -u meow-helper -u meow-panel --since "5 min ago"`).

## Real-server checks (containers, before the VM)

`tests/real/run.sh [nginx] [mariadb] [mysql]` runs the `TestReal*` integration tests against a real nginx, MariaDB and MySQL, each in a throwaway Docker container (`--network none`, no published ports, removed on exit). The test binaries are cross-compiled for the Docker host's architecture and run inside the containers against the worktree mounted read-only. They skip unless `MEOW_REAL_NGINX=1`, `MEOW_REAL_DB=mariadb|mysql` or `MEOW_REAL_LEDGER=1` is set, so `go test ./...` stays offline; never set those on a machine you care about (the nginx tests write under `/etc/nginx` and `/var/www`, the DB tests create and drop `mv_*` objects as root). Images: `NGINX_IMAGE` (default `nginx:stable`, nginx.org's package and layout), `MARIADB_IMAGE` (`mariadb:11.8`), `MYSQL_IMAGE` (`mysql:8.4`).

What they cover:

- `nginx.Stage`: a valid candidate passes; unknown directive, missing brace, include of a missing file and a missing certificate fail with nginx's text naming the real path; absolute, quoted, relative, glob and mid-line (`location /x { include ...; }`) includes read the candidate, not the live file; the live tree is byte-identical afterwards and no staging dir is left; the installer's golden vhosts pass.
- Helper actions with the real `nginx -t` and reload: every catalogue snippet (defaults and custom values) previews and applies; a template vhost including all ten (rate-limit's http part, redirects, basic auth) passes, also over HTTPS with a certificate uploaded through `cert.upload`; the running nginx answers a CORS preflight; removing an included snippet fails and rolls back; the file editor's test/save reject a broken vhost or snippet with nginx's text, a valid save marks the vhost user-edited and reset re-renders it.
- DB module on both engines: every statement of create/drop database, create/drop user, set password, grant (presets, custom lists, all of the allowlist), revoke and adopt runs; `SHOW GRANTS` and `List`/`ClassifyLive` agree; `_` in a name is escaped (the grant does not reach `shopxa`); ERROR 1007/1396 map to "exists", 1141 is tolerated on revoke; GRANT never creates an account (MariaDB 1133, MySQL 1410); GRANT OPTION of an adopted account is removed; a password using the whole allowed alphabet works and is never in the client's argv or environment (read from `/proc` while the client waits on stdin), also with the helper's argv.
- The ledger's directory flock: six processes and two goroutines race read-modify-writes on one file on a Linux filesystem; with the lock nothing is lost or resurrected (a control run without it loses most entries).

Last run (arm64): nginx 1.30.8 and 1.31.10, MariaDB 10.11.20, 11.8.10 and 12.3.4, MySQL 8.4.13 and 9.7.4: all pass.

Still needs the VM: systemd units and `systemctl reload` (the containers run `nginx -s reload`), SELinux labels on Rocky/Alma (`restorecon` of `/run/nginx.pid`, contexts of written files), the helper socket's peer-credential check and file modes, certbot and real certificates, the distro packages' paths (Debian/RHEL sockets, `/root/.my.cnf` on RHEL MySQL), the panel's REST layer and the browser UI end to end.

### Isolated sites (`tests/real/run.sh isolation`)

Not in the default set. Builds an image from `NGINX_IMAGE` plus Debian's `php-fpm`, `php-cli`, `curl`, `cron` and `at` (`tests/real/isolation/Dockerfile`; the build needs the network, the container has none) and keeps it as `meow-verify-isolation:<nginx image>`. `tests/real/isolation/check.sh` writes what `meow install` would leave (state file, `env.json`, the `www` pool running as `nginx`), runs the real `meow tune`, `site add a.test` and `site add b.test`, then probes from a PHP script served by site a, both with PHP's file functions (bound by `open_basedir`) and through a shell (bound only by file modes). It prints PASS/FAIL per line; every refusal has a control showing the same probe succeeding on a's own file, and checks that its target exists.

- Must work: static file and PHP of a and b; a session round trip (file 0600, owned by the site user); an upload moved into `public_html` is served; `meow site remove a.test` deletes the account and leaves no file owned by its UID, and b keeps working. After b plants a background process, a PHP worker, a crontab, an at job and files (and a symlink to `/etc/shadow`) in `/tmp`, `/var/tmp` and `/dev/shm`, `meow site remove b.test` leaves none of them; `site add --user <b's user> c.test` (b's name) and `site add d.test` (which gets b's UID) find no process, crontab, at job or temp file of theirs.
- Must fail: from a, reading b's code, `conf.d/php.ini`, nginx and PHP logs and sessions; connecting to b's FPM socket; including b's script while it is in OPcache; serving a symlink a planted to b's file (it answers 404 and nginx logs the refusal; nginx's own user can read the file, so only `disable_symlinks` stops it); the include is refused by OPcache's permission check, not `open_basedir`. OPcache's API (`opcache_get_status()`, `opcache_reset()`) from a, legacy and `panel.test`, and from a's code talking FastCGI to its own socket with a script path that starts with the `restrict_api` prefix; a pool of the check's own, with its script under the prefix, is the control and shows b's script still cached. From the PHP of old sites, reading a's code or connecting to a's socket: legacy's own pool (runs as `site_legacy_test`) and the `www` pool running as `nginx`, through a hand-written `panel.test` vhost standing in for a panel site; each with a control on its own file and on an open socket. Also: every nginx worker runs as `meow-web`.

Faked: `systemctl` is a shim (`tests/real/isolation/systemctl`) that does what the Debian units do: reload nginx with SIGHUP and PHP-FPM with SIGUSR2, restart by stopping and starting the master. Any other unit or verb fails. There is no database, so `--db`, WordPress and Laravel are not covered.

Last run (arm64): nginx 1.30.8, PHP 8.4 on Debian 13: all 105 pass. The symlink to b's file is refused (nginx logs `Too many levels of symbolic links`) and answers 404, as the vhost's `try_files $uri $uri/ =404` turns the refusal into its fallback.

## 0. Install

- [ ] `curl -fsSL <init>/install.sh | sudo bash` then `meow install` (pick pma, wp, certbot; `MEOW_YES=1` is fine). **expect** nginx, DB, PHP running; `/etc/lemp/env.json` exists with the right family, web_user, php list, db engine.
- [ ] `meow panel install --domain panel.example.com`. **expect** units `meow-panel` and `meow-helper` active, vhost in `conf.d`, HTTPS issued, basic-auth login printed (also in `/root/.meow-lemp/credentials`).
- [ ] Note the first-run admin password: `journalctl -u meow-panel --no-pager | head -n 30`.
- [ ] `ls -l /run/lemp/helper.sock`. **expect** mode 0660, group `meow-panel`; `systemctl show meow-helper -p ProtectHome` is not `yes`.
- [ ] `/var/lib/lemp/{acme,acme-challenge}`, `<nginx>/lemp-certs`, `/var/backups/lemp` exist with the intended modes (account dir 0700, backups root-only).

## 1. Helper and auth (highest risk: privilege boundary)

- [ ] Browse to the panel: nginx basic auth prompt, then the panel login, then forced password change.
- [ ] Dashboard shows live CPU, RAM, disk, load, uptime (not dashes). Services panel shows nginx, php-fpm, db as active.
- [ ] As an unprivileged user other than `meow-panel`, `socat - UNIX-CONNECT:/run/lemp/helper.sock` is refused (peer-credential check).
- [ ] Panel process runs as `meow-panel`, helper as root: `ps -o user,cmd -C meow-panel`.
- [ ] 2FA: enable TOTP with a real authenticator, log out/in, recovery code works once, reuse of the same code within 30 s is rejected.
- [ ] API token: create read token, `curl -H "Authorization: Bearer ..." https://<panel>/api/v1/sites` works once `/api/` is exempt from nginx basic auth (see README); write with a read token gets 403.
- [ ] Audit log shows the login, 2FA and token actions, with no secrets in any row.
- [ ] Lockout: 5 bad passwords from one IP lock for 15 minutes.

## 2. Sites and vhosts (installer interop)

- [ ] **Existing meow site**: `meow site add old.example.com --type php --php <ver>` before opening the panel. Sites page offers "Import existing sites"; import it; vhost file is unchanged until you save.
- [ ] Edit and save the imported site: vhost is re-rendered with the `# managed-by: meow-meow-panel` line, `nginx -t` passes, site still serves, a per-site pool exists.
- [ ] Create a new static site and a PHP site from the panel. **expect** `conf.d/<domain>.conf`, docroot `/meow/<domain>/public_html`, correct ownership (`s_<domain>:meow-web`, 640/2750), `meow site list` shows them.
- [ ] Break a vhost on purpose (invalid redirect target via API) and confirm rollback: `nginx -t` fails, old file restored, nginx still running.
- [ ] Panel refuses to overwrite a meow vhost it did not import (409 `vhost_conflict`).
- [ ] Delete a site: vhost, pool, session dir removed; doc root handling matches the UI warning.
- [ ] Redirects, rate limit, basic auth, open_basedir: request each with curl and confirm behaviour.
- [ ] **Rocky/Alma only**: SELinux denials: `ausearch -m avc -ts recent` is empty after creating, editing and deleting a site.

### nginx file editor

- [ ] `/nginx` lists `conf.d/*.conf` and `conf.d/snippets/*.conf` with their state (managed, installer, user-edited, snippet); `00-lemp.conf` and the panel's own vhost are not listed or editable.
- [ ] Open a site's vhost, add `bogus_directive on;`, **Test**. **expect** 422 with nginx's own text naming `/etc/nginx/conf.d/<domain>.conf:<line>` (no `/tmp/meow-nginx-stage-*` path); **Save** of the same content is refused the same way and the file on disk is unchanged (`sha256sum` before/after).
- [ ] Break a snippet a vhost includes (`gzip maybe;` in `snippets/<domain>--gzip.conf`), Test. **expect** 422 naming the snippet file.
- [ ] Valid edit of a panel-managed vhost: Test, then Save. **expect** nginx reloaded, the file now carries the user-edited mark, the site page warns that the panel no longer re-renders it, and saving the site from the panel is refused (409) until **Reset to template**, which re-renders it and drops the edits.
- [ ] Deleting the `# meow-lemp:` header line of a managed vhost in the editor is refused with a message to keep it.
- [ ] **Rocky/Alma only**: after Test and Save, `ausearch -m avc -ts recent` is empty and `/run/nginx.pid` keeps its label.

### Snippet library

- [ ] Site page, **Snippets**: preview each of the ten with defaults and with changed values. **expect** the rendered files and nginx's "test is successful"; nothing is written by a preview (`ls conf.d/snippets`).
- [ ] Enable security-headers, cors (with a specific origin), rate-limit and gzip on a live site. **expect** `curl -sI https://<domain>/` shows the security headers and `Access-Control-Allow-Origin`; `curl -si -X OPTIONS -H 'Origin: https://app.example.org' https://<domain>/` answers 204 with `Access-Control-Allow-Methods` and `Access-Control-Max-Age` (those two are absent on a plain GET); hammering the site gets 429 past the burst; `curl -sI -H 'Accept-Encoding: gzip'` on a large text file is gzipped.
- [ ] Enable rate-limit on two sites. **expect** two zones (`limit_req_zone ... zone=meow_<domain>`), `nginx -t` passes.
- [ ] Disable each snippet. **expect** the include goes from the vhost first, then the files go; `nginx -t` passes at every step.
- [ ] Drift `row_without_file`: enable gzip, delete its file by hand (`rm conf.d/snippets/<domain>--gzip.conf`), reload the page. **expect** the drift message; saving the snippet's settings writes the file again. Then edit the file by hand (drop the header line): saving and disabling are refused until the edit is undone.
- [ ] Drift `file_without_row`: copy a snippet file of the panel's format into `conf.d/snippets/` for a snippet that is not enabled. **expect** the drift message; **Disable** removes the file and answers 200 (it used to answer 404); a second Disable with neither row nor file answers 404.
- [ ] Failed rollback: make an undo step fail (e.g. `chattr +i` the snippet file, then disable a snippet whose include removal must be undone). **expect** the error says "The rollback did not finish; not undone: ..." naming the steps, and the snippet list shows the resulting drift.
- [ ] Delete a site with gzip and rate-limit enabled (panel, then again with `meow site remove`). **expect** its `conf.d/snippets/<domain>--*.conf` files (rate-limit's `.http.conf` too) go with the vhost; a file of that name without the `# meow-snippet:` header line stays and the helper journal (or the CLI) names it. Disabling a site keeps its snippet files, and enabling it again passes `nginx -t`.
- [ ] Orphans from older deletions: copy a panel snippet file for a domain that has no site into `conf.d/snippets/`. **expect** `/nginx` labels it "Snippet of a deleted site"; the next site deletion removes it (one extra `nginx -t` and reload). If a hand-written config still includes it, that sweep rolls back and the deletion still succeeds with a notice.

## 3. PHP config

- [ ] `/php` shows installed versions. Change `upload_max_filesize`, save; `php-fpm -t` passes; `php -i | grep upload_max` via a test script reflects it; reloading does not break other sites.
- [ ] Setting a key both here and with `meow php set`: the panel's file `zz-meow-panel.ini` wins (documented).

## 4. Certificates (certbot)

- [ ] On a throwaway VM, configure Certbot to use the Let’s Encrypt staging directory. Point the test domain’s DNS and any configured www alias to the VM and allow public TCP port 80.
- [ ] Create each site preset with **Enable Let’s Encrypt**. **Expect** the panel to continue setup after navigation, display the certificate and expiry under **Network & HTTPS**, and negotiate HTTP/2 over TLS. Check WordPress and Laravel’s application URLs.
- [ ] Set custom HTTP and HTTPS ports and allow them in the firewall. On an enforcing SELinux host, label the ports `http_port_t`. **Expect** a redirect from the configured HTTP port to the configured HTTPS port, a successful ACME challenge on port 80, and a 404 for an ordinary request on port 80.
- [ ] Create a site with DNS missing or pointed away from the VM. **Expect** an actionable setup error and a working HTTP vhost. Correct DNS, retry from **Network & HTTPS**, and check that HTTPS is enabled.
- [ ] Run `certbot renew --cert-name DOMAIN --dry-run --run-deploy-hooks` for the test site. **Expect** the public port-80 challenge to pass and the deploy hook to reload Nginx.
- [ ] Verify that a certificate from `meow ssl other.example.com` appears in Certificates. Upload a custom certificate and key and check that a valid pair is accepted and a mismatched or expired pair is rejected.

## 5. Databases

- [ ] Create a database and a user with a generated password (shown once), grant, revoke. `mariadb -e 'show grants for ...'` matches.
- [ ] Reserved/system names (`mysql`, `test_*`) are refused; the helper only drops DBs it created.
- [ ] Import a small `.sql` and export one; check file integrity and that a large file fails cleanly with a size error.
- [ ] Deleting a database needs the typed confirmation and the `?confirm=` check.
- [ ] `meow db list` on a server with an installer-provisioned site (`wp`/`laravel`): databases, users and grants match `SHOW DATABASES` / `SHOW GRANTS`; the managed ones are flagged. **expect** a database with `_` in its name shows its grants under that name (not `shop\_a`).
- [ ] `meow db create shop_a`, `meow db user add app --db shop_a --priv read_only` (password printed once, also in the credentials store), `meow db grant app shop_a --priv select,insert,create view`, `meow db user passwd app`, `meow db revoke app shop_a`, `meow db user drop app`, `meow db drop shop_a`. **expect** each matches `SHOW GRANTS FOR 'app'@'localhost'`; `--dry-run` previews and changes nothing; the `owned_resources` table in `/var/lib/lemp/meow-db/state.db` lists exactly what exists.
- [ ] `meow db drop mysql`, `meow db drop test_x`, `meow db drop <a database meow did not create>`: refused before any SQL. `ps -ef | grep -E 'mariadb|mysql'` while a `meow db user add` runs never shows the password.
- [ ] **RHEL + MySQL only**: the commands work through `/root/.my.cnf` (`--defaults-extra-file`); move the file away and expect a clean `db client failed: ERROR 1045` with no client output.
- [ ] Panel **Databases**: the live list (`/api/v1/db-server/live`) shows databases and accounts created outside the panel as unmanaged; **Adopt** one database and one account, then manage them (grant, password, drop). **expect** an account whose live privileges are outside the allowlist (MariaDB `DELETE HISTORY` only, say) shows as not expressible and cannot be silently rewritten.
- [ ] **Remote access** (each engine on Debian and Rocky): a fresh install leaves `99-lemp-network.cnf`/`zz-lemp-network.cnf` local only; `ss -ltnp | grep -E '3306|33060'` shows `127.0.0.1:3306` and no 33060 (MySQL). On a host installed before it (no file), `meow update` changes nothing and the Databases page warns with **Restrict to this server only**. Turn it on as admin: the confirmation explains the allowed host and the firewall, the server restarts, `ss` shows `0.0.0.0:3306`, no firewall rule appears; a `user@<client ip>` account then connects from another host once the firewall allows it. Turn it off again. As operator and viewer the switch is hidden. Add `bind-address = 10.9.9.9` in a later file (`zzz.cnf`) and turn it on: **expect** "did not take the setting", the previous file back and the server running. `meow tune` keeps the network file byte for byte.
- [ ] Adopt an account created with `GRANT ALL ON db.* ... WITH GRANT OPTION`, set its grant to read_write in the panel. **expect** `SHOW GRANTS` has no `WITH GRANT OPTION` afterwards; the same after a revoke.
- [ ] Custom privileges: pick a list (e.g. SELECT, INSERT, TRIGGER); the panel shows it back in canonical order; one equal to a preset shows as that preset; `GRANT OPTION`, `FILE`, `SUPER` cannot be chosen and are refused by the API.
- [ ] Panel and CLI at once: create a database in the panel while `meow db create` runs in a shell. **expect** both end up in `owned_resources` (serialized SQLite transactions), nothing lost.

## 6. Services and logs

- [ ] Restart/reload nginx and php-fpm from `/services`; stop/start a non-critical unit; statuses update.
- [ ] `/logs`: nginx access/error, a site log, php-fpm and DB logs are listed and tail correctly. **Check the guessed paths**: `/var/log/php<ver>-fpm.log` (Debian), remi paths (Rocky), `/var/log/mysql/error.log`, `/var/log/mariadb/mariadb.log`. Note any missing.
- [ ] Follow mode streams new lines; rotation (`logrotate -f`) does not break it.

## 7. File manager and cron

- [ ] Browse, edit, upload (1 MiB cap), rename, delete inside a site. Symlink escape: `ln -s /etc /var/www/<d>/public/x` then try to open `x/passwd`: refused.
- [ ] New files get the ownership rules (root:web 640 unless under a web-owned writable dir).
- [ ] Cron: create an entry running a PHP script; `/etc/cron.d/lemp-<domain_with_underscores>` is rendered, cron picks it up (`grep CRON /var/log/syslog` or `journalctl -u cron`), the script actually runs as the web user.

## 8. Backups

- [ ] Local job: run now. Archive appears in `/var/backups/lemp` (0600, root), size/sha256 recorded, DB dump included.
- [ ] Restore into a clean copy: delete a file, restore files only; then change a table, restore DB only. Verify both.
- [ ] Encrypted job: passphrase prompt; `age -d` can open the archive with the passphrase; wrong passphrase fails with `bad_passphrase`.
- [ ] Retention: keep-last 2, run 4 times, 2 remain (newest never pruned).
- [ ] Disk full simulation (small tmpfs): run fails with `no_space`, no partial file left.
- [ ] S3 target: Test connection, push, delete local (keep_local off), restore pulls it back. Wrong key gives `auth_failed`; bad endpoint `unreachable`.
- [ ] SFTP target: first Test shows the host fingerprint; pin it; push works; change the pinned value and confirm `host_key_mismatch`.
- [ ] Scheduled job fires at its time and records a run with source `schedule`; restart the panel mid-run and confirm the run is marked failed, not stuck.

## 9. Tools (runs real `meow`)

- [ ] `php_show`, `tune_show`, `status`, `versions`, `verify` produce readable output.
- [ ] WordPress preset on a fresh domain: job completes, site is imported, the generated DB/admin passwords show once and are not in the audit log or job output (`***`).
- [ ] Laravel preset (`--db`), phpMyAdmin install/attach/remove (check `MEOW_REMOVE=y` really removes without prompting).
- [ ] A tool job survives closing the browser; a second run while one runs returns busy; helper restart mid-job leaves no zombie (`pgrep -af meow`).
- [ ] `wp core install` password may appear in `ps` while running (known upstream issue).

## 10. Monitoring

- [ ] Add a webhook (https) and an email channel; Test both.
- [ ] Stop nginx: a service incident opens after 2 checks, notification arrives, restart nginx, recovery notice arrives.
- [ ] Enable "Monitor uptime" on a site; break it with a 500; incident opens; fix; closes.
- [ ] Fill disk past the threshold (fallocate) and expect a disk alert; stop the helper and expect exactly one "helper unreachable" incident, no per-service alert storm.

## 11. Hardening and operations

- [ ] `systemd-analyze security meow-panel meow-helper`: record the scores; look for anything surprising.
- [ ] `ss -ltnp`: panel listens on 127.0.0.1:8443 only.
- [ ] Reboot: both units come back, sessions invalidated as designed, schedules resume, no duplicate scheduler runs.
- [ ] Upgrade path: replace the binary with a rebuilt one, run migrations over an existing DB, confirm no data loss.
- [ ] `meow verify` still passes (manifest), and `meow panel remove` cleans up units and vhost.

## Record results

For each failed item capture: the step, exact error, relevant journal lines, and whether it is a panel bug, an `../init` bug, or an environment issue. Open fixes against the right repo.
