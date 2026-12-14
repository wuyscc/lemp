#!/bin/sh
# meow installer:  curl -fsSL <url>/install.sh | sudo sh -s -- [meow args...]
# Env: MEOW_EDITION=cli|full  override automatic edition selection
#      MEOW_REF=<tag>         release to install (default: latest)
#      MEOW_BASE_URL=<url>    download base (default: GitHub release assets)
#      MEOW_NO_EXEC=1         install without running meow
#      MEOW_BIN_DIR, MEOW_TTY test-only: install dir, prompt device
set -eu

BIN=${MEOW_BIN_DIR:-/usr/local/bin}
TTY=${MEOW_TTY:-/dev/tty}
case ${MEOW_BASE_URL:-} in
  */-/raw/*)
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
available() { command -v "$1" >/dev/null 2>&1; }

ensure_dependencies() {
  for tool in curl tar gzip; do
    available "$tool" || set -- "$@" "$tool"
  done
  if ! available sha256sum && ! available shasum; then
    set -- "$@" coreutils
  fi
  [ "$#" -gt 0 ] || return 0

  info "Installing required packages: $*"
  # Keep package managers from reading the rest of a piped installer.
  if available apt-get; then
    apt-get update || die "could not refresh apt package lists"
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "$@" || die "could not install $*"
  elif available dnf; then
    dnf install -y "$@" || die "could not install $*"
  elif available yum; then
    yum install -y "$@" || die "could not install $*"
  else
    die "install these packages first: $*"
  fi </dev/null

  for tool in curl tar gzip; do
    available "$tool" || die "$tool still missing after package installation"
  done
  available sha256sum || available shasum || die "sha256sum or shasum is required"
}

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

ed=${MEOW_EDITION:-}
if [ -z "$ed" ]; then
  ed=cli
  if [ -f "$BIN/meow-panel" ] || { [ -z "${MEOW_BIN_DIR:-}" ] && [ -f /opt/meow-lemp/panel/meow-panel ]; }; then
    ed=full
  fi
fi
case ${ed:-cli} in
  cli) name=meowlemp-cli-linux-$arch files=meow ;;
  full) name=meowlemp-linux-$arch files="meow meow-panel" ;;
  *) die "unknown edition '$ed' (use cli or full)" ;;
esac

ensure_dependencies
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
  info "Next, set up this server: sudo meow"
  exit 0
fi
export MEOW_EDITION="${ed:-cli}"
export MEOW_BOOTSTRAPPED=1
if [ ! -t 0 ] && ( : <"$TTY" ) 2>/dev/null; then
  # sudo may start pipeline commands in the background of its PTY. Setting
  # the existing mode triggers the foreground handoff before meow polls.
  if [ -t 1 ]; then
    ( settings=$(stty -g) && stty "$settings" ) <"$TTY" 2>/dev/null || :
  fi
  exec "$BIN/meow" "$@" <"$TTY"
fi
exec "$BIN/meow" "$@"
