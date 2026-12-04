#!/bin/sh
# shellcheck disable=SC2016,SC2034  # check() evals single-quoted conditions; RC is read there
# Tests for install.sh using fake release assets served over file://.
set -u
ROOT=$(cd "$(dirname "$0")/.." && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
fails=0

sha() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi; }

mkdir "$T/stub" "$T/rel"
printf '#!/bin/sh\necho "fake-meow $*"\n' >"$T/meow"
printf '#!/bin/sh\necho panel\n' >"$T/lemp-panel"
chmod +x "$T/meow" "$T/lemp-panel"
for arch in amd64 arm64; do
  tar -C "$T" -czf "$T/rel/meowlemp-cli-linux-$arch.tar.gz" meow
  tar -C "$T" -czf "$T/rel/meowlemp-linux-$arch.tar.gz" meow lemp-panel
  for n in cli- ""; do
    f="meowlemp-${n}linux-$arch.tar.gz"
    (cd "$T/rel" && sha "$f" >"$f.sha256")
  done
done
# Stub uname: reports $FAKE_ARCH for -m.
cat >"$T/stub/uname" <<'STUB'
#!/bin/sh
[ "$1" = "-m" ] && echo "$FAKE_ARCH" || echo Linux
STUB
chmod +x "$T/stub/uname"

# run <name> [env assignments...] -- args ; sets OUT and RC, fresh bin dir
run() {
  rm -rf "${T:?}/bin"; mkdir "$T/bin"
  OUT=$(env PATH="$T/stub:$PATH" FAKE_ARCH=x86_64 MEOW_BASE_URL="file://$T/rel" \
    MEOW_BIN_DIR="$T/bin" MEOW_TTY=/nonexistent "$@" 2>&1); RC=$?
}
check() { # name condition (evaluated)
  if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; echo "$OUT"; fails=$((fails+1)); fi
}
has() { [ -x "$T/bin/$1" ]; }
contains() { printf '%s' "$OUT" | grep -q "$1"; }

run MEOW_EDITION=cli sh "$ROOT/install.sh" site add x.com
check "a cli installs meow only and execs" '[ $RC = 0 ] && has meow && ! has lemp-panel && contains "fake-meow site add x.com"'

run MEOW_EDITION=full sh "$ROOT/install.sh" v
check "b full installs meow and lemp-panel" '[ $RC = 0 ] && has meow && has lemp-panel'

run sh "$ROOT/install.sh" v
check "c no tty defaults to cli" '[ $RC = 0 ] && has meow && ! has lemp-panel'

echo 2 >"$T/tty"
run MEOW_TTY="$T/tty" sh "$ROOT/install.sh" v
check "d tty 2 picks full" '[ $RC = 0 ] && has lemp-panel'
echo 1 >"$T/tty"
run MEOW_TTY="$T/tty" sh "$ROOT/install.sh" v
check "d tty 1 picks cli" '[ $RC = 0 ] && has meow && ! has lemp-panel'

cp "$T/rel/meowlemp-cli-linux-amd64.tar.gz.sha256" "$T/sha.bak"
echo "0000000000000000000000000000000000000000000000000000000000000000  meowlemp-cli-linux-amd64.tar.gz" >"$T/rel/meowlemp-cli-linux-amd64.tar.gz.sha256"
run MEOW_EDITION=cli sh "$ROOT/install.sh" v
check "e bad checksum fails, installs nothing" '[ $RC != 0 ] && [ -z "$(ls -A "$T/bin")" ]'
cp "$T/sha.bak" "$T/rel/meowlemp-cli-linux-amd64.tar.gz.sha256"

run FAKE_ARCH=armv7l MEOW_EDITION=cli sh "$ROOT/install.sh" v
check "f unsupported arch" '[ $RC != 0 ] && contains "unsupported architecture"'

run MEOW_EDITION=bogus sh "$ROOT/install.sh" v
check "g bogus edition fails" '[ $RC != 0 ] && [ -z "$(ls -A "$T/bin")" ]'

# arm64 asset is distinguishable: replace its tarball with one holding a different meow
mkdir "$T/arm"; printf '#!/bin/sh\necho arm64-meow\n' >"$T/arm/meow"; chmod +x "$T/arm/meow"
tar -C "$T/arm" -czf "$T/rel/meowlemp-cli-linux-arm64.tar.gz" meow
(cd "$T/rel" && sha meowlemp-cli-linux-arm64.tar.gz >meowlemp-cli-linux-arm64.tar.gz.sha256)
run FAKE_ARCH=aarch64 MEOW_EDITION=cli sh "$ROOT/install.sh"
check "h aarch64 selects arm64 asset" '[ $RC = 0 ] && contains arm64-meow'

[ $fails = 0 ] || { echo "$fails failed"; exit 1; }
echo "all passed"
