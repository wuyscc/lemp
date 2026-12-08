#!/usr/bin/env bash
set -euo pipefail

release=$(cd "$(dirname "$0")/.." && pwd)/.github/scripts/release.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export GITHUB_REPOSITORY=example/meow
export GH_LOG="$tmp/gh.log" ASSETS="$tmp/assets"
export RUNNER_TEMP="$tmp" GITHUB_OUTPUT="$tmp/output"
export PATH="$tmp/bin:$PATH"
mkdir -p "$tmp/bin" "$ASSETS"
cat > "$tmp/bin/gh" <<'GH'
#!/usr/bin/env bash
set -eu
printf '%s\n' "$*" >> "$GH_LOG"
case "$1 ${2:-}" in
  'api --paginate')
    printf '%s' "${RELEASE_DRAFT:-}"
    ;;
  'release view')
    (cd "$ASSETS" && printf '%s\n' *.tar.gz *.sha256)
    if [[ "${EXTRA_ASSET:-}" == 1 ]]; then echo unexpected.tar.gz; fi
    ;;
esac
GH
cat > "$tmp/bin/git-cliff" <<'CLIFF'
#!/usr/bin/env bash
set -eu
case "$1" in
  --bumped-version) echo v1.0.0 ;;
  --current) printf 'Test release notes\n' > "$5" ;;
esac
CLIFF
chmod +x "$tmp/bin/gh" "$tmp/bin/git-cliff"

git init -q --bare "$tmp/remote"
git init -q "$tmp/repo"
cd "$tmp/repo"
git config user.name test
git config user.email test@example.com
git commit -q --allow-empty -m 'feat: test release'
git remote add origin "$tmp/remote"

GITHUB_REF_TYPE=branch bash "$release" prepare "$tmp/bin/git-cliff"
grep -qx tag=v1.0.0 "$GITHUB_OUTPUT"
test -s "$RUNNER_TEMP/RELEASE_NOTES.md"
: > "$GITHUB_OUTPUT"
GITHUB_REF_TYPE=tag GITHUB_REF_NAME=v1.0.0-rc1 bash "$release" prepare "$tmp/bin/git-cliff"
test ! -s "$GITHUB_OUTPUT"
GITHUB_REF_TYPE=tag GITHUB_REF_NAME=v1.0.0 bash "$release" prepare "$tmp/bin/git-cliff"
grep -qx tag=v1.0.0 "$GITHUB_OUTPUT"

p="$RUNNER_TEMP/RELEASE_NOTES.md"
if bash "$release" publish v1.0.0 "$p" "$ASSETS"; then
  echo "Publication succeeded with missing assets" >&2
  exit 1
fi
test -z "$(git ls-remote --tags origin)"
test -z "$(grep '^release create' "$GH_LOG" || true)"

mkdir payload
touch payload/meow payload/lemp-panel
for arch in amd64 arm64; do
  tar -czf "$ASSETS/meowlemp-cli-linux-$arch.tar.gz" -C payload meow
  tar -czf "$ASSETS/meowlemp-linux-$arch.tar.gz" -C payload meow lemp-panel
done
(cd "$ASSETS"; for archive in *.tar.gz; do sha256sum "$archive" > "$archive.sha256"; done)
bash "$release" verify_assets "$ASSETS"
printf 'wrong  meowlemp-linux-arm64.tar.gz\n' > "$ASSETS/meowlemp-linux-arm64.tar.gz.sha256"
if bash "$release" verify_assets "$ASSETS"; then
  echo "Verification accepted a checksum for a different archive" >&2
  exit 1
fi
(cd "$ASSETS"; sha256sum meowlemp-linux-arm64.tar.gz > meowlemp-linux-arm64.tar.gz.sha256)

: > "$GH_LOG"
bash "$release" publish v1.0.0 "$p" "$ASSETS"
grep -q '^release create v1.0.0' "$GH_LOG"
grep -q '^release edit v1.0.0 --draft=false$' "$GH_LOG"

: > "$GH_LOG"
RELEASE_DRAFT=true bash "$release" publish v1.0.0 "$p" "$ASSETS"
test -z "$(grep '^release create' "$GH_LOG" || true)"
grep -q '^release upload v1.0.0 ' "$GH_LOG"
grep -q '^release edit v1.0.0 --draft=false$' "$GH_LOG"

: > "$GH_LOG"
if EXTRA_ASSET=1 RELEASE_DRAFT=true bash "$release" publish v1.0.0 "$p" "$ASSETS"; then
  echo "Publication accepted an unexpected upload" >&2
  exit 1
fi
test -z "$(grep '^release edit' "$GH_LOG" || true)"

: > "$GH_LOG"
RELEASE_DRAFT=false bash "$release" publish v1.0.0 "$p" "$ASSETS"
test -z "$(grep '^release ' "$GH_LOG" || true)"

git commit -q --allow-empty -m 'fix: change release commit'
: > "$GH_LOG"
if bash "$release" publish v1.0.0 "$p" "$ASSETS"; then
  echo "Publication accepted a conflicting tag" >&2
  exit 1
fi
test ! -s "$GH_LOG"
echo "Release workflow fixtures passed"
