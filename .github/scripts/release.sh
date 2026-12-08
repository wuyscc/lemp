#!/usr/bin/env bash
set -euo pipefail

valid_tag() {
  [[ "$1" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
}

local_tag() {
  git -c user.name=github-actions \
    -c user.email='41898282+github-actions[bot]@users.noreply.github.com' \
    tag -a "$1" -m "$1" HEAD
}

prepare() {
  local cliff="$1" tag
  if [[ "$GITHUB_REF_TYPE" == tag ]]; then
    tag="$GITHUB_REF_NAME"
  else
    tag=$(git tag --points-at HEAD --list 'v*' --sort=-version:refname | awk '/^v[0-9]+\.[0-9]+\.[0-9]+$/ && !found++ { print }')
    if [[ -z "$tag" ]]; then
      tag=$("$cliff" --bumped-version)
      if [[ -z "$tag" ]] || git show-ref --verify --quiet "refs/tags/$tag"; then
        echo "No new version to publish."
        return
      fi
      valid_tag "$tag" || { echo "Invalid generated release tag: $tag" >&2; return 1; }
      local_tag "$tag"
    fi
  fi
  if ! valid_tag "$tag"; then
    echo "Skipping non-release tag $tag."
    return
  fi
  "$cliff" --current --strip header --output "$RUNNER_TEMP/RELEASE_NOTES.md"
  test -s "$RUNNER_TEMP/RELEASE_NOTES.md"
  echo "tag=$tag" >> "$GITHUB_OUTPUT"
}

release_archives() {
  local edition arch
  for edition in meowlemp-cli meowlemp; do
    for arch in amd64 arm64; do
      printf '%s-linux-%s.tar.gz\n' "$edition" "$arch"
    done
  done
}

verify_assets() (
  cd "$1"
  local archive expected digest actual members
  while IFS= read -r archive; do
    test -s "$archive" && test -s "$archive.sha256" || {
      echo "Missing release archive or checksum: $archive" >&2
      return 1
    }
    digest=$(awk -v name="$archive" '
      NR == 1 && NF == 2 && ($2 == name || $2 == "*" name) { digest = $1 }
      END { if (NR != 1 || digest == "") exit 1; print digest }
    ' "$archive.sha256") || { echo "Invalid checksum record: $archive.sha256" >&2; return 1; }
    actual=$(sha256sum "$archive")
    if [[ "$digest" != "${actual%% *}" ]]; then
      echo "Checksum mismatch: $archive" >&2
      return 1
    fi
    expected=meow
    if [[ "$archive" == meowlemp-linux-* ]]; then
      expected=$'meow-panel\nmeow'
    fi
    members=$(tar -tzf "$archive" | LC_ALL=C sort)
    test "$members" = "$expected"
  done < <(release_archives)
)

publish() {
  local tag="$1" notes="$2" dir="$3" ref status archive remote_tag expected
  local -a files=()
  valid_tag "$tag" || { echo "Invalid release tag: $tag" >&2; return 1; }
  ref="refs/tags/$tag"
  # Resolve the remote tag at publish time. Checkout may predate another run.
  remote_tag=$(git ls-remote --tags origin "$ref" "$ref^{}")
  if [[ -n "$remote_tag" ]]; then
    expected=$(awk '$2 ~ /\^\{\}$/ { peeled=$1 } NR == 1 { first=$1 }
      END { print (peeled != "" ? peeled : first) }' <<< "$remote_tag")
    if [[ "$expected" != "$(git rev-parse HEAD)" ]]; then
      echo "Release tag $tag points to a different commit." >&2
      return 1
    fi
  fi

  status=$(gh api --paginate "repos/$GITHUB_REPOSITORY/releases?per_page=100" \
    --jq ".[] | select(.tag_name == \"$tag\") | .draft")
  if [[ "$status" == false ]]; then
    echo "$tag is already published."
    return
  fi
  test -s "$notes"
  verify_assets "$dir"
  if [[ -z "$remote_tag" ]]; then
    if ! git show-ref --verify --quiet "$ref"; then
      local_tag "$tag"
    fi
    test "$(git rev-parse "$ref^{}")" = "$(git rev-parse HEAD)"
    git push origin "$ref"
  fi

  if [[ -z "$status" ]]; then
    gh release create "$tag" --verify-tag --draft --title "$tag" --notes-file "$notes"
  fi
  while IFS= read -r archive; do
    files+=("$dir/$archive" "$dir/$archive.sha256")
  done < <(release_archives)
  gh release upload "$tag" "${files[@]}" --clobber
  local uploaded
  uploaded=$(gh release view "$tag" --json assets --jq '.assets[].name' | LC_ALL=C sort)
  if [[ "$uploaded" != "$(printf '%s\n' "${files[@]##*/}" | LC_ALL=C sort)" ]]; then
    echo "Published asset names do not match the release archives and checksums." >&2
    return 1
  fi
  gh release edit "$tag" --draft=false
}

case "${1:-}" in
  prepare|verify_assets|publish) action="$1"; shift; "$action" "$@" ;;
  *) echo "Usage: release.sh {prepare|verify_assets|publish}" >&2; exit 2 ;;
esac
