# VM test checklist

Nothing in the panel has run on real Linux yet; every item below is currently covered only by fakes or a macOS dev stack. Run this on a **throwaway** server, one per family if possible: Debian/Ubuntu and Rocky/Alma (SELinux on). Ordered by risk: stop at the first section that fails, because later ones depend on it.

Prerequisites: a public IP, a domain whose A record points at the VM (for HTTPS and certificates), a second throwaway domain for a site, root SSH. For backups: an S3-compatible bucket (or local MinIO) and an SFTP account you can destroy.

Legend: **expect** = what a pass looks like. If it fails, note the exact output and the journal (`journalctl -u lemp-panel-helper -u lemp-panel --since "5 min ago"`).

## 0. Install

- [ ] `curl -fsSL <init>/install.sh | sudo bash` then `meow install` (pick pma, wp, certbot; `MEOW_YES=1` is fine). **expect** nginx, DB, PHP running; `/etc/lemp/env.json` exists with the right family, sites_root, web_user, php list, db engine.
- [ ] `meow panel install --domain panel.example.com`. **expect** units `lemp-panel` and `lemp-panel-helper` active, vhost in `conf.d`, HTTPS issued, basic-auth login printed (also in `/root/.meow-lemp/credentials`).
- [ ] Note the first-run admin password: `journalctl -u lemp-panel --no-pager | head -n 30`.
- [ ] `ls -l /run/lemp/helper.sock`. **expect** mode 0660, group `lemp-panel`; `systemctl show lemp-panel-helper -p ProtectHome` is not `yes`.
- [ ] `/var/lib/lemp/{acme,acme-challenge}`, `<nginx>/lemp-certs`, `/var/backups/lemp` exist with the intended modes (account dir 0700, backups root-only).

## 1. Helper and auth (highest risk: privilege boundary)

- [ ] Browse to the panel: nginx basic auth prompt, then the panel login, then forced password change.
- [ ] Dashboard shows live CPU, RAM, disk, load, uptime (not dashes). Services panel shows nginx, php-fpm, db as active.
- [ ] As an unprivileged user other than `lemp-panel`, `socat - UNIX-CONNECT:/run/lemp/helper.sock` is refused (peer-credential check).
- [ ] Panel process runs as `lemp-panel`, helper as root: `ps -o user,cmd -C lemp-panel`.
- [ ] 2FA: enable TOTP with a real authenticator, log out/in, recovery code works once, reuse of the same code within 30 s is rejected.
- [ ] API token: create read token, `curl -H "Authorization: Bearer ..." https://<panel>/api/v1/sites` works once `/api/` is exempt from nginx basic auth (see README); write with a read token gets 403.
- [ ] Audit log shows the login, 2FA and token actions, with no secrets in any row.
- [ ] Lockout: 5 bad passwords from one IP lock for 15 minutes.

## 2. Sites and vhosts (installer interop)

- [ ] **Existing meow site**: `meow site add old.example.com --type php --php <ver>` before opening the panel. Sites page offers "Import existing sites"; import it; vhost file is unchanged until you save.
- [ ] Edit and save the imported site: vhost is re-rendered with the `# managed-by: meow-lemp-panel` line, `nginx -t` passes, site still serves, a per-site pool exists.
- [ ] Create a new static site and a PHP site from the panel. **expect** `conf.d/<domain>.conf`, docroot `/var/www/<domain>/public` (or sites_root), correct ownership (root:web group, 640/750), `meow site list` shows them.
- [ ] Break a vhost on purpose (invalid redirect target via API) and confirm rollback: `nginx -t` fails, old file restored, nginx still running.
- [ ] Panel refuses to overwrite a meow vhost it did not import (409 `vhost_conflict`).
- [ ] Delete a site: vhost, pool, session dir removed; doc root handling matches the UI warning.
- [ ] Redirects, rate limit, basic auth, open_basedir: request each with curl and confirm behaviour.
- [ ] **Rocky/Alma only**: SELinux denials: `ausearch -m avc -ts recent` is empty after creating, editing and deleting a site.

## 3. PHP config

- [ ] `/php` shows installed versions. Change `upload_max_filesize`, save; `php-fpm -t` passes; `php -i | grep upload_max` via a test script reflects it; reloading does not break other sites.
- [ ] Setting a key both here and with `meow php set`: the panel's file `zz-lemp-panel.ini` wins (documented).

## 4. Certificates (certbot)

- [ ] Issue a certificate for the second domain from the panel (DNS pointed). **expect** `/etc/letsencrypt/live/<domain>/` created, vhost gets SSL, HTTPS works, the list shows expiry.
- [ ] Issue with a domain that does NOT resolve here: error is a fixed message (challenge/DNS), no CA text leaked, no half-written vhost.
- [ ] `meow ssl other.example.com` certificate shows up in the panel list.
- [ ] Upload a custom cert/key pair: accepted when valid, rejected on mismatch/expired.
- [ ] Renewal: `certbot renew --dry-run`; the deploy hook reloads nginx. Panel manual "renew" says nothing-to-do until 30 days.
- [ ] Rate-limit behaviour: use `--staging`-style testing if possible; otherwise do not hammer production.

## 5. Databases

- [ ] Create a database and a user with a generated password (shown once), grant, revoke. `mariadb -e 'show grants for ...'` matches.
- [ ] Reserved/system names (`mysql`, `test_*`) are refused; the helper only drops DBs it created.
- [ ] Import a small `.sql` and export one; check file integrity and that a large file fails cleanly with a size error.
- [ ] Deleting a database needs the typed confirmation and the `?confirm=` check.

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

- [ ] `systemd-analyze security lemp-panel lemp-panel-helper`: record the scores; look for anything surprising.
- [ ] `ss -ltnp`: panel listens on 127.0.0.1:8443 only.
- [ ] Reboot: both units come back, sessions invalidated as designed, schedules resume, no duplicate scheduler runs.
- [ ] Upgrade path: replace the binary with a rebuilt one, run migrations over an existing DB, confirm no data loss.
- [ ] `meow verify` still passes (manifest), and `meow panel remove` cleans up units and vhost.

## Record results

For each failed item capture: the step, exact error, relevant journal lines, and whether it is a panel bug, an `../init` bug, or an environment issue. Open fixes against the right repo.
