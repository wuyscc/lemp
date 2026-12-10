#!/bin/sh
# Real-server checks: runs the MEOW_REAL_* integration tests against a real
# nginx, MariaDB and MySQL, each in a throwaway container. Nothing listens on
# the host (--network none, no -p); the test binaries are cross-compiled for
# the Docker host's architecture and run INSIDE the containers, against the
# worktree bind-mounted read-only. Every container is removed on exit.
#
#   tests/real/run.sh            # nginx, mariadb, mysql
#   tests/real/run.sh nginx      # only some of them
#   tests/real/run.sh cli        # CLI smoke check
#   tests/real/run.sh isolation  # isolated sites against real nginx and PHP-FPM
#                                # (builds an image; needs network for apt once)
#
# Images can be overridden: NGINX_IMAGE, MARIADB_IMAGE, MYSQL_IMAGE, DEBIAN_IMAGE.
# See docs/VM-TEST.md "Real-server checks" for what this covers.
set -eu
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
NGINX_IMAGE=${NGINX_IMAGE:-nginx:stable}
MARIADB_IMAGE=${MARIADB_IMAGE:-mariadb:11.8}
MYSQL_IMAGE=${MYSQL_IMAGE:-mysql:8.4}
DEBIAN_IMAGE=${DEBIAN_IMAGE:-debian:bookworm-slim}
P=meow-verify-$$
OUT=$(mktemp -d)
cleanup() {
  for c in nginx mariadb mysql cli isolation systemd; do docker rm -f -v "$P-$c" >/dev/null 2>&1 || true; done
  rm -rf "$OUT"
}
trap cleanup EXIT INT TERM

WHAT=${*:-nginx mariadb mysql}
ARCH=$(docker version --format '{{.Server.Arch}}')
fails=0

build() { # build <name> <package>
  (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go test -c -o "$OUT/$1.test" "$2")
}

# start <name> <image> [env...]: a container with no network and the source
# mounted read-only at /src.
start() {
  n=$1 img=$2
  shift 2
  envs=""
  for e in "$@"; do envs="$envs -e $e"; done
  # shellcheck disable=SC2086  # envs is a list of -e flags
  docker run -d --name "$P-$n" --network none $envs -v "$ROOT:/src:ro" "$img" >/dev/null
}

# t <container> <binary> <package dir> <env...>: run the Real tests.
t() {
  c=$1 bin=$2 dir=$3
  shift 3
  docker cp "$OUT/$bin.test" "$P-$c:/tmp/$bin.test" >/dev/null
  envs=""
  for e in "$@"; do envs="$envs -e $e"; done
  echo "--- $c: $bin ($dir)"
  # shellcheck disable=SC2086
  if ! docker exec -w "/src/$dir" $envs "$P-$c" "/tmp/$bin.test" -test.run '^TestReal' -test.v -test.count=1; then
    fails=$((fails + 1))
  fi
}

# waitdb <container> <client>: the image's entrypoint first runs a temporary
# server for initialisation and then execs the real one as PID 1.
waitdb() {
  i=0
  while [ $i -lt 120 ]; do
    comm=$(docker exec "$P-$1" cat /proc/1/comm 2>/dev/null || true)
    case $comm in
    mysqld | mariadbd)
      if echo 'SELECT 1' | docker exec -i "$P-$1" "$2" >/dev/null 2>&1; then return 0; fi
      ;;
    esac
    i=$((i + 1))
    sleep 1
  done
  echo "$1 did not come up" >&2
  docker logs "$P-$1" 2>&1 | tail -20 >&2
  return 1
}

for w in $WHAT; do
  case $w in
  nginx)
    build nginx ./internal/core/stack/nginx
    build helper ./internal/panel/helper
    start nginx "$NGINX_IMAGE"
    docker exec "$P-nginx" nginx -v
    t nginx nginx internal/core/stack/nginx MEOW_REAL_NGINX=1
    t nginx helper internal/panel/helper MEOW_REAL_NGINX=1
    ;;
  mariadb | mysql)
    build db ./internal/core/stack/db
    if [ "$w" = mariadb ]; then
      start mariadb "$MARIADB_IMAGE" MARIADB_ALLOW_EMPTY_ROOT_PASSWORD=1
    else
      start mysql "$MYSQL_IMAGE" MYSQL_ALLOW_EMPTY_PASSWORD=yes
    fi
    waitdb "$w" "$w"
    docker exec "$P-$w" "$w" --version
    t "$w" db internal/core/stack/db MEOW_REAL_DB="$w" MEOW_REAL_LEDGER=1
    ;;
  cli)
    (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -o "$OUT/meow" ./cmd/meow)
    docker run -d --name "$P-cli" --network none -v "$ROOT:/src:ro" "$DEBIAN_IMAGE" sleep 300 >/dev/null
    docker cp "$OUT/meow" "$P-cli:/usr/local/bin/meow" >/dev/null
    echo "--- cli: smoke ($DEBIAN_IMAGE)"
    if ! docker exec "$P-cli" meow version ||
      ! docker exec "$P-cli" meow help >/dev/null ||
      ! docker exec "$P-cli" meow completion bash >/dev/null; then
      fails=$((fails + 1))
    fi
    doc_out=$(docker exec "$P-cli" meow doctor 2>&1 || true)
    printf '%s\n' "$doc_out"
    case $doc_out in
    *"Cannot read /etc/os-release"*)
      echo "FAIL: doctor failed to read /etc/os-release" >&2
      fails=$((fails + 1))
      ;;
    *"systemd is required."* | *"OS: debian"*)
      ;;
    *)
      echo "FAIL: unexpected doctor output" >&2
      fails=$((fails + 1))
      ;;
    esac
    ;;
  isolation)
    # The image is $NGINX_IMAGE plus Debian's PHP-FPM, kept as a cache under
    # meow-verify-isolation:<nginx image>; remove it with docker rmi. Building
    # it needs the network, the container itself has none.
    (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -o "$OUT/meow" ./cmd/meow)
    img=meow-verify-isolation:$(printf '%s' "$NGINX_IMAGE" | tr -c 'A-Za-z0-9_.-' -)
    docker build -q -t "$img" --build-arg NGINX_IMAGE="$NGINX_IMAGE" "$ROOT/tests/real/isolation" >/dev/null
    docker run -d --name "$P-isolation" --network none --init "$img" >/dev/null
    docker cp "$OUT/meow" "$P-isolation:/usr/local/bin/meow" >/dev/null
    docker cp "$ROOT/tests/real/isolation/check.sh" "$P-isolation:/check.sh" >/dev/null
    echo "--- isolation ($NGINX_IMAGE)"
    if ! docker exec "$P-isolation" sh /check.sh; then
      fails=$((fails + 1))
    fi
    ;;
  systemd)
    mkdir "$OUT/releases"
    (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -ldflags "-s -w" -o "$OUT/meow" ./cmd/meow)
    (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -ldflags "-s -w" -o "$OUT/meow-panel" ./cmd/meow-panel)
    build dbsocket ./internal/panel/dbsocket
    (cd "$OUT" && COPYFILE_DISABLE=1 tar -czf "releases/meowlemp-cli-linux-$ARCH.tar.gz" meow)
    (cd "$OUT" && COPYFILE_DISABLE=1 tar -czf "releases/meowlemp-linux-$ARCH.tar.gz" meow meow-panel)
    (cd "$OUT/releases" && for archive in *.tar.gz; do
      if command -v sha256sum >/dev/null; then
        sha256sum "$archive" >"$archive.sha256"
      else
        shasum -a 256 "$archive" >"$archive.sha256"
      fi
    done)
    docker build -q -t meow-verify-systemd "$ROOT/tests/real/systemd" >/dev/null
    docker run -d --name "$P-systemd" --network none --privileged --cgroupns=host \
      --tmpfs /tmp --tmpfs /run --tmpfs /run/lock \
      -v /sys/fs/cgroup:/sys/fs/cgroup:rw meow-verify-systemd >/dev/null
    docker cp "$OUT/releases" "$P-systemd:/opt/releases" >/dev/null
    docker cp "$OUT/dbsocket.test" "$P-systemd:/opt/dbsocket.test" >/dev/null
    docker cp "$ROOT/testdata/env.json" "$P-systemd:/opt/env.json" >/dev/null
    docker cp "$ROOT/tests/real/systemd/state.sh" "$P-systemd:/state.sh" >/dev/null
    docker cp "$ROOT/tests/real/systemd/check.sh" "$P-systemd:/check.sh" >/dev/null
    echo "--- systemd"
    if ! docker exec "$P-systemd" sh /state.sh "$ARCH"; then
      fails=$((fails + 1))
    fi
    if ! docker exec "$P-systemd" sh /check.sh; then
      fails=$((fails + 1))
    fi
    ;;
  *)
    echo "unknown target $w (nginx, mariadb, mysql, cli, isolation, systemd)" >&2
    exit 2
    ;;
  esac
done

if [ $fails -ne 0 ]; then
  echo "FAIL: $fails test binary run(s) failed"
  exit 1
fi
echo "PASS"
