#!/usr/bin/env bash
# Smoke test inside a container without systemd: stubs systemctl, runs `meow install`.
# Usage: docker run --rm -v "$PWD":/src:ro IMAGE bash /src/tests/smoke.sh
set -u
command -v curl >/dev/null || { apt-get update -qq && apt-get install -y -qq curl >/dev/null; }
cat <<'EOF' > /usr/local/bin/systemctl
#!/bin/sh
[ "$1" = is-active ] && exit 3
exit 0
EOF
chmod +x /usr/local/bin/systemctl
export MEOW_LOG=/tmp/meow-lemp.log
export MEOW_YES=${MEOW_YES:-1}
meow_bin=${MEOW_BIN:-/src/meow}
[ -x "$meow_bin" ] || meow_bin=$(command -v meow || echo /src/meow)
"$meow_bin" install; rc=$?
echo "--- exit $rc"
cat /etc/lemp/env.json 2>/dev/null
[[ $rc -eq 0 ]] || { echo "--- log tail"; tail -20 /tmp/meow-lemp.log; }
exit $rc
