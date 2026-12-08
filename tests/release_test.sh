#!/bin/sh
set -eu

cd "$(dirname "$0")/.."

fail() { echo "FAIL: $1" >&2; exit 1; }
ok() { echo "ok: $1"; }

make release-cli release-full VERSION=t1

for e in meowlemp-cli meowlemp; do
	for a in amd64 arm64; do
		n="$e-linux-$a.tar.gz"
		[ -f "dist/$n" ] || fail "missing dist/$n"
		[ -f "dist/$n.sha256" ] || fail "missing dist/$n.sha256"
		ok "$n and .sha256 exist"
	done
done

[ "$(tar -tzf dist/meowlemp-cli-linux-amd64.tar.gz | LC_ALL=C sort)" = "meow" ] || fail "cli tarball contents"
ok "cli tarball lists exactly meow"

want="$(printf 'meow\nmeow-panel')"
[ "$(tar -tzf dist/meowlemp-linux-amd64.tar.gz | LC_ALL=C sort)" = "$want" ] || fail "full tarball contents"
ok "full tarball lists meow-panel and meow"

magic="$(tar -xzOf dist/meowlemp-cli-linux-amd64.tar.gz meow 2>/dev/null | head -c4)"
[ "$magic" = "$(printf '\177ELF')" ] || fail "meow is not ELF"
ok "meow has ELF header"

if command -v sha256sum >/dev/null 2>&1; then
	check="sha256sum -c"
else
	check="shasum -a 256 -c"
fi
for f in dist/*.sha256; do
	(cd dist && $check "$(basename "$f")" >/dev/null) || fail "hash mismatch for $f"
done
ok "sha256 files verify"
