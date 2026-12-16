#!/bin/sh
# meow installer:  curl -fsSL <url>/install.sh | sudo sh -s -- [meow args...]
# Env: MEOW_EDITION=cli|full  override automatic edition selection
#      MEOW_REF=<tag>         release to install (default: latest)
#      MEOW_BASE_URL=<url>    download base (default: GitHub release assets)
#      MEOW_NO_EXEC=1         install without running meow
#      MEOW_BIN_DIR, MEOW_TTY test-only: install dir, prompt device
#      MEOW_PREFLIGHT_ROOT test-only: filesystem fixture (with MEOW_BIN_DIR)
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
handoff_tty() {
  # Setting sudo's PTY to its existing mode triggers the foreground handoff.
  if [ -t 1 ]; then
    ( settings=$(stty -g) && stty "$settings" ) <"$TTY" 2>/dev/null || :
  fi
}

check_os() {
  [ "$(uname -s)" = Linux ] || die "Linux is required"
  os_release=$preflight_root/etc/os-release
  [ -r "$os_release" ] || die "cannot read /etc/os-release"
  # Read data without sourcing it. Keep the floors in sync with sys.ParseOSRelease.
  read_release_key() {
    awk -F= -v key="$1" '
      { field=$1; gsub(/^[[:space:]]+|[[:space:]]+$/, "", field) }
      field == key {
        value=substr($0,index($0,"=")+1)
        gsub(/^[[:space:]]+|[[:space:]]+$/, "", value)
        quote=substr(value,1,1)
        if (length(value)>=2 && (quote=="\"" || quote==sprintf("%c",39)) && substr(value,length(value),1)==quote)
          value=substr(value,2,length(value)-2)
      }
      END { print value }
    ' "$os_release"
  }
  os_id=$(read_release_key ID)
  os_version=$(read_release_key VERSION_ID)
  case $os_id in
    ubuntu) family=debian; minimum=22 ;;
    debian) family=debian; minimum=11 ;;
    rocky|almalinux|rhel|centos) family=rhel; minimum=8 ;;
    *) die "unsupported distribution: ${os_id:-unknown} ${os_version:-unknown}" ;;
  esac
  os_major=${os_version%%.*}
  case $os_major in
    ''|*[!0-9]*) die "invalid version for $os_id: ${os_version:-unknown}" ;;
  esac
  [ "$os_major" -ge "$minimum" ] 2>/dev/null ||
    die "unsupported version: $os_id $os_version (major version $minimum or newer is required)"
  systemctl show --property=Version --value >/dev/null 2>&1 || die "a running systemd manager is required"
}

# TestFreshInventory checks these inventories against the Go preflight.
fresh_packages='nginx nginx-core nginx-full nginx-light nginx-extras apache2 httpd caddy lighttpd openlitespeed lsws mariadb* mysql* percona* php*'
fresh_services='nginx apache2 httpd caddy lighttpd lsws openlitespeed mariadb mysql mysqld php-fpm'
fresh_ports='80 443'
fresh_web_roots='/var/www /usr/share/nginx/html'

check_fresh_server() (
  # Package patterns are data for case, independent of files in the caller's directory.
  set -f
  case $family in
    debian)
      packages=$(dpkg-query -W -f='${db:Status-Abbrev} ${Package}\n') || die "cannot read the installed package database"
      packages=$(printf '%s\n' "$packages" | awk 'substr($1, 2, 1) == "i" {print $2}')
      ;;
    rhel)
      packages=$(rpm -qa --qf '%{NAME}\n') || die "cannot read the installed package database"
      ;;
  esac
  # EL vendor packages can use mixed case (for example, MariaDB-server).
  packages=$(printf '%s\n' "$packages" | LC_ALL=C awk 'NF {print tolower($0) ":" $0}')
  blocked=0
  reason() { info "$*"; blocked=1; }
  for entry in $packages; do
    for pattern in $fresh_packages; do
      # The inventory includes package globs.
      # shellcheck disable=SC2254
      case ${entry%%:*} in
        $pattern) reason "Package installed: ${entry#*:}"; break ;;
      esac
    done
  done
  for service in $fresh_services; do
    if systemctl is-active --quiet "$service" || systemctl is-enabled --quiet "$service" 2>/dev/null; then
      reason "Service active or enabled: $service"
    fi
  done
  if listeners=$(ss -ltnH 2>/dev/null); then
    ports=$(printf '%s\n' "$listeners" | awk -v watched="$fresh_ports" '
      BEGIN { n=split(watched, ports) }
      { sub(/^.*:/,"",$4); seen[$4]=1 }
      END { for (i=1; i<=n; i++) if (seen[ports[i]]) print ports[i] }')
  else
    [ -r "$preflight_root/proc/net/tcp" ] || die "cannot inspect TCP listeners (ss and /proc/net/tcp unavailable)"
    set -- "$preflight_root/proc/net/tcp"
    if [ -e "$preflight_root/proc/net/tcp6" ]; then set -- "$@" "$preflight_root/proc/net/tcp6"; fi
    ports=$(awk -v watched="$fresh_ports" '
      BEGIN { n=split(watched, ports) }
      $4=="0A" { sub(/^.*:/,"",$2); seen[$2]=1 }
      END { for (i=1; i<=n; i++) if (seen[sprintf("%04X",ports[i])]) print ports[i] }' "$@") ||
      die "cannot inspect TCP listeners"
  fi
  for port in $ports; do reason "Port $port is listening"; done
  for dir in $fresh_web_roots; do
    [ -d "$preflight_root$dir" ] || continue
    content=$(find -H "$preflight_root$dir" \( -type f -o -type l \) -print -quit) ||
      die "cannot inspect $dir"
    [ -z "$content" ] || reason "$dir holds site content"
  done
  [ ! -e "$preflight_root/etc/meow-lemp/state" ] || reason "Meow is already installed. Use sudo meow update."
  [ ! -e "$preflight_root/etc/lemp/env.json" ] || reason "/etc/lemp/env.json exists"
  checkpoint=$preflight_root/etc/meow-lemp/install-checkpoint.json
  if [ -e "$checkpoint" ] || [ -L "$checkpoint" ]; then
    reason "An install checkpoint exists. Use sudo meow install --resume."
  fi
  [ "$blocked" = 0 ] || die "bootstrap requires a fresh server"
)

ensure_dependencies() {
  for tool in curl tar gzip; do
    available "$tool" || set -- "$@" "$tool"
  done
  if ! available sha256sum && ! available shasum; then
    set -- "$@" coreutils
  fi
  [ "$#" -gt 0 ] || return 0

  info "Installing required packages"
  dependency_output=$tmp/dependencies.log
  # Keep package managers from reading the rest of a piped installer.
  failure=
  if available apt-get; then
    apt-get -qq update || failure="could not refresh apt package lists"
    if [ -z "$failure" ]; then
      DEBIAN_FRONTEND=noninteractive apt-get -qq install -y --no-install-recommends "$@" || failure="could not install $*"
    fi
  elif available dnf; then
    dnf -q install -y "$@" || failure="could not install $*"
  elif available yum; then
    yum -q install -y "$@" || failure="could not install $*"
  else
    failure="install these packages first: $*"
  fi </dev/null >"$dependency_output" 2>&1
  if [ -n "$bootstrap_log" ]; then
    (umask 077; cat "$dependency_output" >>"$bootstrap_log") 2>/dev/null || :
  fi
  if [ -n "$failure" ]; then
    tail -n 15 "$dependency_output" >&2
    die "$failure"
  fi

  for tool in curl tar gzip; do
    available "$tool" || die "$tool still missing after package installation"
  done
  available sha256sum || available shasum || die "sha256sum or shasum is required"
}

case $(uname -m) in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) die "unsupported architecture: $(uname -m)" ;;
esac

preflight_root=
if [ -n "${MEOW_BIN_DIR:-}" ]; then preflight_root=${MEOW_PREFLIGHT_ROOT:-}; fi
check_os
check_fresh_server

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

ed=${MEOW_EDITION:-}
if [ -z "$ed" ]; then
  ed=cli
  if [ -f "$BIN/meow-panel" ] || { [ -z "${MEOW_BIN_DIR:-}" ] && [ -f /opt/meow-lemp/panel/meow-panel ]; }; then
    ed=full
  elif [ "${MEOW_YES:-}" != 1 ] && [ "${MEOW_NO_EXEC:-}" != 1 ] &&
       [ -z "${MEOW_INSTALL_PROFILE:-}" ] &&
       { [ "$#" -eq 0 ] || { [ "$#" -eq 1 ] && [ "$1" = install ]; }; } &&
       { [ -t 0 ] || { [ -t 0 ] <"$TTY"; } 2>/dev/null; }; then
    if [ ! -t 0 ]; then handoff_tty; fi
    while :; do
      printf 'Install Meow edition [1] CLI + web panel, [2] CLI only (default 1): ' >&2
      if [ -t 0 ]; then
        IFS= read -r answer || exit 1
      else
        IFS= read -r answer <"$TTY" || exit 1
      fi
      case "$answer" in
        ''|1|full) ed=full; break ;;
        2|cli) ed=cli; break ;;
        *) info "Enter 1 or 2." ;;
      esac
    done
  fi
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
ensure_dependencies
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
  handoff_tty
  exec "$BIN/meow" "$@" <"$TTY"
fi
exec "$BIN/meow" "$@"
