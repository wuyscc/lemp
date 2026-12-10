#!/bin/sh
# Run in a disposable, network-disabled systemd container.
set -eu
die() { echo "FAIL: $*" >&2; journalctl -n 70 --no-pager >&2; exit 1; }

i=0
until systemctl list-units >/dev/null 2>&1; do
  i=$((i + 1))
  [ "$i" -lt 30 ] || die "systemd did not start"
  sleep 1
done

arch=$1
cd /opt/releases
cli=meowlemp-cli-linux-$arch.tar.gz
full=meowlemp-linux-$arch.tar.gz
sha256sum -c "$cli.sha256" -c "$full.sha256"
mkdir -p /opt/bootstrap
tar -xzf "$full" -C /opt/bootstrap
bootstrap=/opt/bootstrap/meow
export MEOW_YES=1

# Start with an old CLI and fail its first pre-update backup before touching it.
install -m 0755 /bin/false /usr/local/bin/meow
mkdir -p /var/backups/lemp
touch /var/backups/lemp/state
"$bootstrap" update --file "$PWD/$cli" --check
"$bootstrap" update --file "$PWD/$cli" --dry-run
test ! -e /var/lib/lemp/meow-db/state.db || die "check/preview initialized state"
if "$bootstrap" update --file "$PWD/$cli"; then
  die "backup failure allowed an update"
fi
cmp /bin/false /usr/local/bin/meow
rm /var/backups/lemp/state
"$bootstrap" update
meow update --file "$PWD/$cli" --check | grep 'up to date'
systemctl is-enabled meow-state-backup.timer
systemctl is-active meow-state-backup.timer
meow backup state
echo "PASS: network-disabled CLI update, backup gate, offline resume and timer"

# The same disposable host now represents a full installation with legacy
# registry files and active legacy services.
systemctl stop meow-state-backup.timer
mv /var/lib/lemp/meow-db /tmp/first-state
install -m 0755 /bin/false /usr/local/bin/meow-panel
id lemp >/dev/null 2>&1 || useradd --system --user-group --shell /usr/sbin/nologin lemp
mkdir -p /etc/nginx /etc/lemp /etc/meow-lemp /etc/logrotate.d /meow /var/lib/meow-panel /tmp/legacy-panel
cp /opt/env.json /etc/lemp/env.json
umask 077
printf '%s\n' '{"dbs":["shop"],"users":["app@localhost"]}' >/var/lib/lemp/db-owned.json
printf '%s\n' '{"version":1,"sites":[{"domain":"shop.test","id":"0123abcd","user":"s_shop_test","uid":991,"gid":991,"state":"active"}]}' >/etc/meow-lemp/sites.json
/opt/bootstrap/meow-panel init-admin -data /tmp/legacy-panel -user operator -pass linux-test-password
mv /tmp/legacy-panel/panel.db /var/lib/meow-panel/panel.db
chown -R lemp:lemp /var/lib/meow-panel
for unit in meow-helper meow-panel; do
  printf '[Service]\nExecStart=/bin/sleep infinity\n' >"/etc/systemd/system/$unit.service"
done
systemctl daemon-reload
systemctl start meow-helper.service meow-panel.service
meow update --file "$PWD/$full"
systemctl is-active meow-helper.service meow-panel.service meow-db.socket meow-state-backup.timer
systemd-analyze verify meow-db.service meow-db.socket meow-panel.service meow-helper.service meow-state-backup.timer
test "$(stat -c '%U:%G %a' /var/lib/lemp/meow-db)" = "meow-db:meow-db 700"
test "$(stat -c '%U:%G %a' /var/lib/lemp/meow-db/state.db)" = "meow-db:meow-db 600"
test "$(stat -c '%U:%G %a' /run/meow-db.sock)" = "meow-db:lemp 660"
runuser -u lemp -- env MEOW_REAL_PANEL_SOCKET=1 /opt/dbsocket.test -test.run '^TestRealSystemdPanelSocket$' -test.v
systemctl is-active meow-db.service
dbdir=/var/lib/lemp/meow-db
test "$(sqlite3 -readonly "$dbdir/state.db" 'SELECT COUNT(*) FROM owned_resources')" = 2
test "$(sqlite3 -readonly "$dbdir/state.db" 'SELECT account FROM isolated_sites WHERE domain = "shop.test"')" = s_shop_test
systemctl start meow-state-backup.service
snapshot=$(meow backup state)
(cd "$snapshot" && sha256sum -c SHA256SUMS)
for archive in /var/backups/lemp/state/migration-*; do
  (cd "$archive" && sha256sum -c SHA256SUMS)
done
echo "PASS: network-disabled full update, legacy cutover and restricted systemd database socket"

# Restore the verified state and key with all writers stopped, then read the
# encrypted record through the real panel socket.
systemctl stop meow-panel.service meow-helper.service meow-db.socket meow-db.service
systemctl stop meow-state-backup.timer
previous=$(mktemp -d /var/backups/lemp/state/before-restore.XXXXXXXX)
for file in state.db state.db-wal state.db-shm; do
  if [ -e "$dbdir/$file" ]; then mv -- "$dbdir/$file" "$previous/"; fi
done
key=/var/lib/meow-panel/backup.key
mv -- "$key" "$previous/"
test "$(sqlite3 -readonly "$snapshot/state.db" 'PRAGMA integrity_check; PRAGMA foreign_key_check;')" = ok
install -m 0600 -o meow-db -g meow-db "$snapshot/state.db" "$dbdir/state.db"
test "$(sqlite3 "$dbdir/state.db" 'PRAGMA journal_mode=WAL;')" = wal
install -m 0600 -o lemp -g lemp "$snapshot/backup.key" "$key"
systemctl start meow-helper.service meow-panel.service meow-state-backup.timer
runuser -u lemp -- env MEOW_REAL_PANEL_SOCKET=1 MEOW_RESTORED_PANEL_STATE=1 \
  /opt/dbsocket.test -test.run '^TestRealSystemdPanelSocket$' -test.v
echo "PASS: restored panel data and decrypted a setting using the restored key"
