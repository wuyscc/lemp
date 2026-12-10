# Offline updates and host state recovery

## Update from a local release

Download the archive and its published SHA-256 sidecar from the same release
on a trusted connected machine. Transfer both files to the server. Keep the
archive's published name for the installed edition and CPU:

| Edition | x86-64 | ARM64 |
| --- | --- | --- |
| CLI | `meowlemp-cli-linux-amd64.tar.gz` | `meowlemp-cli-linux-arm64.tar.gz` |
| Full | `meowlemp-linux-amd64.tar.gz` | `meowlemp-linux-arm64.tar.gz` |

```sh
sudo meow update --file /media/releases/meowlemp-linux-amd64.tar.gz --check
sudo meow update --file /media/releases/meowlemp-linux-amd64.tar.gz --dry-run
sudo meow update --file /media/releases/meowlemp-linux-amd64.tar.gz
```

The first command verifies the archive and compares its binaries with the
installation. The second verifies it and previews the changes. The updater
reads `<archive>.sha256` unless you supply `--checksum-file PATH`. Local
release verification and installation run offline. Repository package checks
are a separate command.

On the first update with the new updater, pause other administrative commands
until it finishes. The updater stops legacy panel writers and imports the
database ownership registry, site isolation registry, and panel database into
`/var/lib/lemp/meow-db/state.db`. It preserves the original files in a
root-only `migration-*` backup, including any panel WAL and encryption key.
Treat the old paths as historical after the upgrade.

If the update stops after staging the release, run `sudo meow update` to
resume it offline. The checkpoint contains the verified binaries. The update
requires a successful pre-update snapshot before binary replacement.

### Bootstrap an updater that predates `--file`

Run the following in a root shell. Adjust the directory and archive for your
host. Verify the sidecar before extracting and executing the new CLI:

```sh
sudo -i
cd /media/releases
archive=meowlemp-linux-amd64.tar.gz
sha256sum -c "$archive.sha256" || exit 1
umask 077
bootstrap=$(mktemp -d)
tar -xOzf "$archive" meow >"$bootstrap/meow" || exit 1
chmod 0700 "$bootstrap/meow"
"$bootstrap/meow" update --file "$PWD/$archive"
```

Keep the bootstrap CLI until the update finishes. If an interruption leaves
the old binary installed, rerun `"$bootstrap/meow" update` to resume the
checkpoint. This also works for the first update on an online legacy host.

## Back up and verify state

Run `sudo meow backup state` to print the path of a verified snapshot. Both
editions store snapshots under `/var/backups/lemp/state`. Each state snapshot
contains a standalone SQLite database with committed WAL data, a SHA-256
manifest, and the panel's `backup.key` when present. Protect exported snapshots
as secrets because the key can decrypt stored panel settings. The daily
`meow-state-backup.timer` is persistent and retains the last seven successful
scheduled snapshots. Manual, migration, and pre-update snapshots are retained
independently.

The snapshot covers meow's SQLite records. Restore application databases,
site files, OS accounts, and service configuration from their own backups as
needed.

## Restore a snapshot

Use a `manual-*`, `pre-update-*`, or `scheduled-*` snapshot taken with
the shared database. A `migration-*` archive holds the original legacy
files for investigating or re-running the legacy import. On a full host,
choose a snapshot that contains the panel accounts and data you want to
restore.

1. Open a root shell and pause administrative commands. On a full host, stop
   both panel services and the database socket and service. On both editions,
   stop scheduled backups during recovery.

   ```sh
   systemctl stop meow-panel.service meow-helper.service meow-db.socket meow-db.service
   systemctl stop meow-state-backup.timer meow-state-backup.service
   ```

2. Set `snapshot` to the directory printed by the backup command. Verify all
   files in its manifest. Use the SQLite command-line tool to check that
   `integrity_check` prints `ok` and `foreign_key_check` prints no rows.

   ```sh
   cd "$snapshot"
   sha256sum -c SHA256SUMS
   sqlite3 -readonly state.db 'PRAGMA integrity_check; PRAGMA foreign_key_check;'
   ```

3. Preserve the current state and the key before restoring. Move the old
   database and its sidecars together to a private directory, so SQLite opens
   the restored database with a fresh WAL. Set `owner=root` on CLI hosts
   and `owner=meow-db` on full hosts.

   ```sh
   umask 077
   previous=$(mktemp -d /var/backups/lemp/state/before-restore.XXXXXXXX)
   state=/var/lib/lemp/meow-db
   for file in state.db state.db-wal state.db-shm; do
     if [ -e "$state/$file" ]; then mv -- "$state/$file" "$previous/"; fi
   done
   install -d -m 0700 -o "$owner" -g "$owner" "$state"
   install -m 0600 -o "$owner" -g "$owner" "$snapshot/state.db" "$state/state.db"
   sqlite3 "$state/state.db" 'PRAGMA journal_mode=WAL;'

   key=/var/lib/meow-panel/backup.key
   if [ -e "$key" ]; then mv -- "$key" "$previous/"; fi
   if [ -f "$snapshot/backup.key" ]; then
     install -d -m 0750 -o lemp -g lemp "$(dirname "$key")"
     install -m 0600 -o lemp -g lemp "$snapshot/backup.key" "$key"
   fi
   ```

4. Reconcile the restored records with live state before using commands that
   change database privileges or site accounts.

   ```sh
   sqlite3 -readonly "$state/state.db" \
     'SELECT kind, name FROM owned_resources ORDER BY kind, name;
      SELECT domain, account, uid, gid, state FROM isolated_sites ORDER BY domain;'
   ```

   Compare database names and accounts with `SHOW DATABASES` and
   `SELECT User, Host FROM mysql.user` on MySQL or MariaDB. Check grants with
   `SHOW GRANTS` for the relevant user and host. Confirm that each restored
   name still belongs to the original managed resource. A resource deleted
   and recreated under the same name needs separate verification.

   For each isolated site, compare its account, UID and GID with
   `getent passwd ACCOUNT` and `getent group GID`. Review its file ownership,
   PHP-FPM pool, and vhost against `nginx -T`. Investigate provisioning
   entries, missing resources, and UID/GID mismatches with the services
   stopped. Reconcile confirmed stale records before resuming operations.

5. On full hosts, start `meow-helper.service` and `meow-panel.service`.
   Starting the panel activates the database socket and applies any pending
   panel schema migrations. Sign in and check a
   restored encrypted setting. On both editions, start
   `meow-state-backup.timer` and take a new manual snapshot.
