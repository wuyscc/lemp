#!/bin/sh
# shellcheck disable=SC2016,SC2034  # check() evals single-quoted conditions; RC is read there
# Tests for install.sh using fake release assets served over file://.
set -u
ROOT=$(cd "$(dirname "$0")/.." && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
fails=0
# Prefer dash (strictest POSIX sh; its EXIT trap does not fire on exec).
SH="sh"
if command -v dash >/dev/null 2>&1; then SH=dash; fi

sha() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi; }

mkdir -p "$T/stub" "$T/rel" "$T/host/etc" "$T/host/proc/net"
printf 'ID=ubuntu\nVERSION_ID="24.04"\n' >"$T/host/etc/os-release"
printf 'sl local_address rem_address st\n' >"$T/host/proc/net/tcp"
printf '#!/bin/sh\necho "fake-meow $*"\n' >"$T/meow"
printf '#!/bin/sh\necho panel\n' >"$T/meow-panel"
chmod +x "$T/meow" "$T/meow-panel"
for arch in amd64 arm64; do
  tar -C "$T" -czf "$T/rel/meowlemp-cli-linux-$arch.tar.gz" meow
  tar -C "$T" -czf "$T/rel/meowlemp-linux-$arch.tar.gz" meow meow-panel
  for n in cli- ""; do
    f="meowlemp-${n}linux-$arch.tar.gz"
    (cd "$T/rel" && sha "$f" >"$f.sha256")
  done
done
# Stub uname: reports $FAKE_ARCH for -m.
cat >"$T/stub/uname" <<'STUB'
#!/bin/sh
[ "$1" = "-m" ] && echo "$FAKE_ARCH" || echo "${FAKE_KERNEL:-Linux}"
STUB
cat >"$T/stub/systemctl" <<'STUB'
#!/bin/sh
case $1 in
  show) [ "${FAKE_SYSTEMD:-yes}" = yes ] ;;
  is-active|is-enabled) [ -n "${FAKE_SERVICE:-}" ] && [ "$3" = "$FAKE_SERVICE" ] ;;
esac
STUB
cat >"$T/stub/dpkg-query" <<'STUB'
#!/bin/sh
[ "${FAKE_PACKAGE_DB:-yes}" = yes ] || exit 1
printf '%s\n' "${FAKE_PACKAGE:-}"
STUB
cat >"$T/stub/rpm" <<'STUB'
#!/bin/sh
printf '%s\n' "${FAKE_PACKAGE:-}"
STUB
cat >"$T/stub/ss" <<'STUB'
#!/bin/sh
[ "${FAKE_SS:-yes}" = yes ] || exit 1
printf '%s\n' "${FAKE_LISTENER:-}"
STUB
chmod +x "$T/stub/"*

# run <name> [env assignments...] -- args ; sets OUT and RC, fresh bin dir
run() {
  rm -rf "${T:?}/bin" "${T:?}/tmp"; mkdir "$T/bin" "$T/tmp"
  [ -z "${SEED:-}" ] || echo sentinel >"$T/bin/meow"
  [ -z "${SEED_FULL:-}" ] || cp "$T/meow-panel" "$T/bin/meow-panel"
  SEED=''
  SEED_FULL=''
  OUT=$(env PATH="$T/stub:$PATH" FAKE_ARCH=x86_64 MEOW_BASE_URL="file://$T/rel" \
    TMPDIR="$T/tmp" MEOW_BIN_DIR="$T/bin" MEOW_PREFLIGHT_ROOT="$T/host" MEOW_TTY=/nonexistent "$@" 2>&1); RC=$?
}
check() { # name condition (evaluated)
  if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; echo "$OUT"; fails=$((fails+1)); fi
}
sentinel() { [ "$(cat "$T/bin/meow")" = sentinel ]; }
# swap_rel <name> <dir>: serve tarball of <dir>'s contents as <name>, with matching sha
swap_rel() {
  tar -C "$2" -cf - . | gzip >"$T/rel/$1.tar.gz"
  (cd "$T/rel" && sha "$1.tar.gz" >"$1.tar.gz.sha256")
}
has() { [ -x "$T/bin/$1" ]; }
contains() { printf '%s' "$OUT" | grep -q "$1"; }

# Simulate a minimal host without exposing any real package manager.
minimal="$T/minimal"
mkdir "$minimal"
for tool in awk curl gzip mktemp mkdir rm cut install mv ln; do
  ln -s "$(command -v "$tool")" "$minimal/$tool"
done
for tool in uname systemctl dpkg-query ss; do ln -s "$T/stub/$tool" "$minimal/$tool"; done
if command -v sha256sum >/dev/null 2>&1; then checksum=sha256sum; else checksum=shasum; fi
ln -s "$(command -v "$checksum")" "$minimal/$checksum"
cat >"$minimal/apt-get" <<'STUB'
#!/bin/sh
echo "apt-get $*"
[ "$1" = update ] || ln -s "$REAL_TAR" "$PATH/tar"
STUB
chmod +x "$minimal/apt-get"
run PATH="$minimal" REAL_TAR="$(command -v tar)" "$(command -v "$SH")" "$ROOT/install.sh"
check "missing tar is installed before download" '[ $RC = 0 ] && contains "apt-get update" && contains "apt-get install -y --no-install-recommends tar$" && has meow'
run PATH="$minimal" "$(command -v "$SH")" "$ROOT/install.sh"
check "existing tools skip package installation" '[ $RC = 0 ] && ! contains apt-get'
rm "$minimal/tar" "$minimal/apt-get"
run PATH="$minimal" "$(command -v "$SH")" "$ROOT/install.sh"
check "missing package manager fails before download" '[ $RC != 0 ] && contains "install these packages first: tar" && ! contains Downloading'

while read -r distro version verdict; do
  printf "ID='%s'\nVERSION_ID=\"%s\"\n" "$distro" "$version" >"$T/host/etc/os-release"
  run MEOW_NO_EXEC=1 "$SH" "$ROOT/install.sh"
  if [ "$verdict" = supported ]; then
    check "$distro $version is supported" '[ $RC = 0 ] && has meow'
  else
    check "$distro $version is rejected early" '[ $RC != 0 ] && ! contains Downloading && ! has meow'
  fi
done <"$ROOT/tests/testdata/bootstrap-os.txt"
printf 'ID=ubuntu\nVERSION_ID="24.04"\n' >"$T/host/etc/os-release"

run MEOW_EDITION=cli "$SH" "$ROOT/install.sh" site add x.com
check "a cli installs meow only and execs" '[ $RC = 0 ] && has meow && ! has meow-panel && contains "fake-meow site add x.com"'

run MEOW_EDITION=full "$SH" "$ROOT/install.sh" v
check "b full installs meow and meow-panel" '[ $RC = 0 ] && has meow && has meow-panel'

run "$SH" "$ROOT/install.sh" v
check "c no tty defaults to cli" '[ $RC = 0 ] && has meow && ! has meow-panel'

echo 2 >"$T/tty"
run MEOW_TTY="$T/tty" "$SH" "$ROOT/install.sh" v
check "d fresh install with a tty still downloads CLI" '[ $RC = 0 ] && has meow && ! has meow-panel && contains "Installed cli edition"'
SEED_FULL=1; run "$SH" "$ROOT/install.sh" v
check "d rerun preserves full edition" '[ $RC = 0 ] && has meow-panel && contains "Installed full edition"'
SEED_FULL=1; run MEOW_EDITION=cli "$SH" "$ROOT/install.sh" v
check "d override downloads CLI on a full install" '[ $RC = 0 ] && has meow-panel && contains "Installed cli edition"'

cp "$T/rel/meowlemp-cli-linux-amd64.tar.gz.sha256" "$T/sha.bak"
echo "0000000000000000000000000000000000000000000000000000000000000000  meowlemp-cli-linux-amd64.tar.gz" >"$T/rel/meowlemp-cli-linux-amd64.tar.gz.sha256"
SEED=1; run MEOW_EDITION=cli "$SH" "$ROOT/install.sh" v
check "e bad checksum fails, old meow untouched" '[ $RC != 0 ] && contains "checksum mismatch" && sentinel && [ "$(ls -A "$T/bin")" = meow ]'
cp "$T/sha.bak" "$T/rel/meowlemp-cli-linux-amd64.tar.gz.sha256"

run FAKE_ARCH=armv7l MEOW_EDITION=cli "$SH" "$ROOT/install.sh" v
check "f unsupported arch" '[ $RC != 0 ] && contains "unsupported architecture"'

SEED=1; run FAKE_KERNEL=Darwin "$SH" "$ROOT/install.sh"
check "non-Linux fails before download" '[ $RC != 0 ] && contains "Linux is required" && ! contains Downloading && sentinel'
SEED=1; run FAKE_PACKAGE='ii  nginx-core' MEOW_NO_EXEC=1 "$SH" "$ROOT/install.sh"
check "installed packages block binary-only bootstrap" '[ $RC != 0 ] && contains "Package installed: nginx-core" && ! contains Downloading && sentinel'
SEED=1; run FAKE_SERVICE=caddy FAKE_LISTENER='LISTEN 0 4096 [::]:443 [::]:*' "$SH" "$ROOT/install.sh"
check "service and port findings are both reported" '[ $RC != 0 ] && contains "Service active or enabled: caddy" && contains "Port 443 is listening" && sentinel'
while IFS='|' read -r kind evidence expected; do
  SEED=1
  case $kind in
    package) run FAKE_PACKAGE="ii  $evidence" "$SH" "$ROOT/install.sh" ;;
    held) run FAKE_PACKAGE="hi  $evidence" "$SH" "$ROOT/install.sh" ;;
    package-db) run FAKE_PACKAGE_DB=no "$SH" "$ROOT/install.sh" ;;
    systemd) run FAKE_SYSTEMD=no "$SH" "$ROOT/install.sh" ;;
    service) run FAKE_SERVICE="$evidence" "$SH" "$ROOT/install.sh" ;;
    proc)
      printf 'sl local_address rem_address st\n0: 00000000:%04X 00000000:0000 0A\n' "$evidence" >"$T/host/proc/net/tcp"
      run FAKE_SS=no "$SH" "$ROOT/install.sh"
      printf 'sl local_address rem_address st\n' >"$T/host/proc/net/tcp"
      ;;
    unavailable)
      mv "$T/host/proc/net/tcp" "$T/tcp"
      run FAKE_SS=no "$SH" "$ROOT/install.sh"
      mv "$T/tcp" "$T/host/proc/net/tcp"
      ;;
    content|checkpoint)
      mkdir -p "$(dirname "$T/host$evidence")"
      touch "$T/host$evidence"
      run "$SH" "$ROOT/install.sh"
      rm "$T/host$evidence"
      ;;
    symlink)
      mkdir -p "$(dirname "$T/host$evidence")"
      ln -s "$T/host/missing-site" "$T/host$evidence"
      run "$SH" "$ROOT/install.sh"
      rm "$T/host$evidence"
      ;;
    *) echo "Unknown fresh server fixture: $kind"; exit 1 ;;
  esac
  check "fresh server fixture $kind $evidence" '[ "$RC" != 0 ] && printf "%s\n" "$OUT" | grep -Fqi "$expected" && ! contains Downloading && sentinel'
done <"$ROOT/tests/testdata/fresh-server.txt"
mkdir -p "$T/host/var/www" "$T/host/etc/meow-lemp"
touch "$T/host/var/www/index.html"
touch "$T/host/etc/meow-lemp/state" "$T/host/etc/meow-lemp/install-checkpoint.json"
run "$SH" "$ROOT/install.sh" update
check "web files and Meow state block bootstrap" '[ $RC != 0 ] && contains "holds site content" && contains "sudo meow update" && contains "sudo meow install --resume" && ! contains Downloading'
rm "$T/host/var/www/index.html" "$T/host/etc/meow-lemp/state" "$T/host/etc/meow-lemp/install-checkpoint.json"

run MEOW_EDITION=bogus "$SH" "$ROOT/install.sh" v
check "g bogus edition fails" '[ $RC != 0 ] && contains "unknown edition" && [ -z "$(ls -A "$T/bin")" ]'

# arm64 asset is distinguishable: replace its tarball with one holding a different meow
mkdir "$T/arm"; printf '#!/bin/sh\necho arm64-meow\n' >"$T/arm/meow"; chmod +x "$T/arm/meow"
tar -C "$T/arm" -czf "$T/rel/meowlemp-cli-linux-arm64.tar.gz" meow
(cd "$T/rel" && sha meowlemp-cli-linux-arm64.tar.gz >meowlemp-cli-linux-arm64.tar.gz.sha256)
run FAKE_ARCH=aarch64 MEOW_EDITION=cli "$SH" "$ROOT/install.sh"
check "h aarch64 selects arm64 asset" '[ $RC = 0 ] && contains arm64-meow'

# successful and failed runs leave nothing in TMPDIR
run MEOW_EDITION=full "$SH" "$ROOT/install.sh" v
check "i success leaves no tmp dir" '[ $RC = 0 ] && [ -z "$(ls -A "$T/tmp")" ]'

# bad archives: full tarball lacking meow-panel, extra file, symlink meow
mkdir "$T/bad1"; cp "$T/meow" "$T/bad1/"
swap_rel meowlemp-linux-amd64 "$T/bad1"
SEED=1; run MEOW_EDITION=full "$SH" "$ROOT/install.sh" v
check "j full missing meow-panel: bad archive, old meow untouched" '[ $RC != 0 ] && contains "bad archive" && sentinel && [ "$(ls -A "$T/bin")" = meow ] && [ -z "$(ls -A "$T/tmp")" ]'

mkdir "$T/bad2"; cp "$T/meow" "$T/bad2/"; echo junk >"$T/bad2/evil"
swap_rel meowlemp-cli-linux-amd64 "$T/bad2"
run MEOW_EDITION=cli "$SH" "$ROOT/install.sh" v
check "k extra file in tarball is ignored, not installed" '[ $RC = 0 ] && has meow && [ "$(ls -A "$T/bin")" = meow ]'

mkdir "$T/bad3"; ln -s /bin/sh "$T/bad3/meow"
swap_rel meowlemp-cli-linux-amd64 "$T/bad3"
SEED=1; run MEOW_EDITION=cli "$SH" "$ROOT/install.sh" v
check "l symlink meow rejected, old meow untouched" '[ $RC != 0 ] && contains "bad archive" && sentinel && [ "$(ls -A "$T/bin")" = meow ]'

# SIGTERM mid-download: stub curl signals its parent (install.sh) then lingers.
mkdir "$T/stubc"
printf '#!/bin/sh\nkill -TERM "$PPID"\nsleep 1\n' >"$T/stubc/curl"
chmod +x "$T/stubc/curl"
SEED=1; run PATH="$T/stubc:$T/stub:$PATH" MEOW_EDITION=full "$SH" "$ROOT/install.sh" v
check "m SIGTERM exits 143, cleans up, old meow untouched" '[ $RC = 143 ] && ! contains "checksum mismatch" && sentinel && [ "$(ls -A "$T/bin")" = meow ] && [ -z "$(ls -A "$T/tmp")" ]'

# piped install (stdin not a tty) reattaches $TTY for meow
mkdir "$T/ttyin"
printf '#!/bin/sh\nread -r line && echo "stdin:$line"\n' >"$T/ttyin/meow"
chmod +x "$T/ttyin/meow"
swap_rel meowlemp-cli-linux-amd64 "$T/ttyin"
printf 'yes\n' >"$T/tty"
run MEOW_EDITION=cli MEOW_TTY="$T/tty" "$SH" "$ROOT/install.sh" </dev/null
check "n piped stdin reattaches TTY for meow" '[ $RC = 0 ] && contains "stdin:yes"'

# MEOW_NO_EXEC=1 installs binary without execing meow
mkdir "$T/noexec"
printf '#!/bin/sh\necho "should-not-exec"\nexit 42\n' >"$T/noexec/meow"
chmod +x "$T/noexec/meow"
swap_rel meowlemp-cli-linux-amd64 "$T/noexec"
run MEOW_EDITION=cli MEOW_NO_EXEC=1 "$SH" "$ROOT/install.sh" site add x.com
check "o MEOW_NO_EXEC=1 installs without execing" '[ $RC = 0 ] && has meow && ! contains "should-not-exec" && contains "Downloading meow cli (linux/amd64)..." && contains "Checksum verified" && contains "Installed cli edition"'

[ $fails = 0 ] || { echo "$fails failed"; exit 1; }
echo "all passed"
