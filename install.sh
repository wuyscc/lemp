#!/bin/sh
# meow installer:  curl -fsSL <url>/install.sh | sudo sh -s -- [meow args...]
# Env: MEOW_EDITION=cli|full  skip the edition prompt (no TTY => cli)
#      MEOW_REF=<tag>         release to install (default: latest)
#      MEOW_BASE_URL=<url>    download base (default: GitHub release assets)
#      MEOW_NO_EXEC=1         install without running meow
#      MEOW_BIN_DIR, MEOW_TTY test-only: install dir, prompt device
set -eu

BIN=${MEOW_BIN_DIR:-/usr/local/bin}
TTY=${MEOW_TTY:-/dev/tty}
bridge=0
case ${MEOW_BASE_URL:-} in
  */-/raw/*)
    bridge=1
    MEOW_BASE_URL=
    [ "${MEOW_REF:-}" = main ] && MEOW_REF=
    ;;
esac
REF=${MEOW_REF:-latest}
REL=https://github.com/wuyscc/lemp/releases
[ "$REF" = latest ] && REL=$REL/latest/download || REL=$REL/download/$REF
BASE=${MEOW_BASE_URL:-$REL}

c_cyan="" c_green="" c_red="" c_bold="" c_dim="" c_reset=""
sym_info='*' sym_ok='+' sym_err='x'
if [ -t 2 ] && [ "${TERM:-}" != dumb ]; then
  if [ -z "${NO_COLOR:-}" ]; then
    esc=$(printf '\033')
    c_cyan="${esc}[36m" c_green="${esc}[32m" c_red="${esc}[31m"
    c_bold="${esc}[1m" c_dim="${esc}[2m" c_reset="${esc}[0m"
  fi
  case ${LC_ALL:-${LC_CTYPE:-${LANG:-}}} in
    *UTF-8*|*utf-8*|*utf8*|*UTF8*) sym_info='›' sym_ok='✓' sym_err='✗' ;;
  esac
fi

info() { printf '%s%s%s %s\n' "$c_cyan" "$sym_info" "$c_reset" "$*" >&2; }
ok()   { printf '%s%s%s %s\n' "$c_green" "$sym_ok" "$c_reset" "$*" >&2; }
die()  { printf '%s%s%s %sinstall.sh:%s %s\n' "$c_red" "$sym_err" "$c_reset" "$c_bold" "$c_reset" "$*" >&2; exit 1; }
[ -n "${MEOW_BIN_DIR:-}" ] || [ "$(id -u)" = 0 ] || die "run as root (use sudo)"
command -v curl >/dev/null 2>&1 || die "curl is required"

bootstrap_log=
if [ -z "${MEOW_BIN_DIR:-}" ]; then
  log_dir=/var/log/meow-lemp/bootstrap
  if (umask 022; mkdir -p "${log_dir%/*}"; umask 077; mkdir -p "$log_dir") 2>/dev/null; then
    bootstrap_log="$log_dir/$(date -u +%F).log"
    find "$log_dir" -maxdepth 1 -type f -name '????-??-??.log' -mtime +6 -delete 2>/dev/null || :
  fi
fi
record() {
  [ -n "$bootstrap_log" ] || return 0
  (umask 077; printf '%s bootstrap %s\n' "$(date -u +%FT%TZ)" "$1" >>"$bootstrap_log") 2>/dev/null || :
}

case $(uname -m) in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) die "unsupported architecture: $(uname -m)" ;;
esac

restore_edition_terminal() {
  stty "$edition_terminal" <&3 2>/dev/null || :
}

draw_editions() {
  cli_mark=' ' full_mark=' '
  case $ed in
    cli) cli_mark='>' ;;
    full) full_mark='>' ;;
  esac
  printf '%s Command line only\n%s Command line + control panel\n' \
    "$cli_mark" "$full_mark" >&2
}

edition_key() {
  # Read a single byte without letting od buffer subsequent keypresses.
  key=$({ dd bs=1 count=1 <&3 2>/dev/null || printf '\003'; } | LC_ALL=C od -A n -t u1) ||
    die "could not read edition choice"
  # od pads the decimal byte with spaces.
  key=${key#"${key%%[! ]*}"}
  key=${key%% *}
}

choose_edition() {
  [ -t 3 ] && [ -t 2 ] && [ "${TERM:-}" != dumb ] || return 1
  edition_terminal=$(stty -g <&3 2>/dev/null) || return 1
  trap restore_edition_terminal EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 131' QUIT
  trap 'exit 143' TERM
  # A bounded read lets the shell handle signals sent during the prompt.
  if ! stty -icanon -echo -isig min 0 time 10 <&3 2>/dev/null; then
    restore_edition_terminal
    trap - EXIT HUP INT QUIT TERM
    return 1
  fi

  ed=cli
  printf '%s\n' 'Choose what to download' \
    'Server setup comes after this download.' \
    'You can add the panel during server setup.' \
    'Up/Down to move, Enter to select, Esc to cancel' >&2
  draw_editions
  while :; do
    edition_key
    case $key in
      3|4) exit 130 ;;
      10|13) break ;;
      27)
        # Distinguish Escape from the beginning of a CSI or SS3 arrow.
        stty min 0 time 2 <&3 || die "could not set edition input timeout"
        edition_key
        case $key in
          79|91) edition_key ;;
          *) exit 130 ;;
        esac
        stty min 0 time 10 <&3 || die "could not set edition input timeout"
        case $key in
          3|4) exit 130 ;;
          65) ed=cli ;;
          66) ed=full ;;
          *) continue ;;
        esac
        printf '\033[2A' >&2
        draw_editions
        ;;
    esac
  done
  restore_edition_terminal
  trap - EXIT HUP INT QUIT TERM
}

ed=${MEOW_EDITION:-}
if [ -z "$ed" ] && [ "$bridge" -eq 1 ]; then
  if [ -e /opt/meow-lemp/panel/meow-panel ]; then
    ed=full
  else
    ed=cli
  fi
elif [ -z "$ed" ] && ( : <"$TTY" ) 2>/dev/null; then
  # Keep the descriptor open while the EXIT trap restores the terminal.
  exec 3<"$TTY"
  if ! choose_edition; then
    printf '%s\n' "Choose what to download" \
      "Server setup comes after this download." \
      "You can add the panel during server setup." \
      "  1) Command line only (cli)" \
      "  2) Command line + control panel (full)" >&2
    printf 'Edition [1]: ' >&2
    read -r choice <&3 || choice=
    case $choice in
      2|full) ed=full ;;
      ""|1|cli) ed=cli ;;
      *) die "unknown choice '$choice'" ;;
    esac
  fi
  exec 3<&-
fi
case ${ed:-cli} in
  cli) name=meowlemp-cli-linux-$arch files=meow ;;
  full) name=meowlemp-linux-$arch files="meow meow-panel" ;;
  *) die "unknown edition '$ed' (use cli or full)" ;;
esac

tmp=$(mktemp -d)
cleanup() { rm -rf "$tmp"; for b in ${files:-}; do rm -f "$BIN/.$b.new.$$"; done; }
finish() {
  exit_status=$1
  cleanup
  record "exit=$exit_status"
}
trap 'finish "$?"' EXIT
trap "exit 130" INT
trap "exit 143" TERM
record "download started"
info "[1/3] Downloading meow ${ed:-cli} ${c_dim}(linux/$arch)${c_reset}..."
if [ -t 2 ] && [ "${TERM:-}" != dumb ]; then
  curl -fL --progress-bar "$BASE/$name.tar.gz" -o "$tmp/$name.tar.gz" || die "download failed"
else
  curl -fsSL "$BASE/$name.tar.gz" -o "$tmp/$name.tar.gz" || die "download failed"
fi
info "[2/3] Verifying checksum"
record "checksum verification started"
curl -fsSL "$BASE/$name.tar.gz.sha256" -o "$tmp/sum" || die "checksum download failed"
if command -v sha256sum >/dev/null 2>&1; then got=$(sha256sum "$tmp/$name.tar.gz"); else got=$(shasum -a 256 "$tmp/$name.tar.gz"); fi
[ "${got%% *}" = "$(cut -d' ' -f1 "$tmp/sum")" ] || die "checksum mismatch"
ok "Checksum verified"
mkdir "$tmp/x" && tar -xzf "$tmp/$name.tar.gz" -C "$tmp/x"

for b in $files; do
  [ -f "$tmp/x/$b" ] && [ ! -L "$tmp/x/$b" ] || die "bad archive: $b missing or not a regular file"
done
info "[3/3] Installing binaries"
record "binary installation started"
mkdir -p "$BIN"
for b in $files; do
  install -m 0755 "$tmp/x/$b" "$BIN/.$b.new.$$"
done
for b in $files; do
  [ -L "$BIN/$b" ] && rm -f "$BIN/$b"
  mv -f "$BIN/.$b.new.$$" "$BIN/$b"
done
ok "Installed ${c_bold}${ed:-cli}${c_reset} edition to $BIN"
record "bootstrap complete"
cleanup; trap - EXIT
if [ "${MEOW_NO_EXEC:-}" = "1" ]; then
  exit 0
fi
info "meow is installed. Next, choose what to set up on this server."
export MEOW_EDITION="${ed:-cli}"
export MEOW_BOOTSTRAPPED=1
if [ ! -t 0 ] && ( : <"$TTY" ) 2>/dev/null; then
  exec "$BIN/meow" "$@" <"$TTY"
fi
exec "$BIN/meow" "$@"
