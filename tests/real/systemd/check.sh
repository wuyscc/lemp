#!/bin/sh
# Proves that a helper-sandboxed unit cannot run useradd directly, yet can
# create and remove a site account (and clean its host /tmp files) via
# systemd-run + meow isolation account add|remove.
set -u
fails=0
pass() { echo "PASS: $1"; }
fail() { fails=$((fails + 1)); echo "FAIL: $1"; }

# Wait for systemd to be ready.
i=0
while [ $i -lt 30 ]; do
  if systemctl list-units >/dev/null 2>&1; then break; fi
  i=$((i + 1))
  sleep 1
done

mkdir -p /etc/meow-lemp /meow /var/lib/meow-lemp/acme
groupadd -f meow-web

SANDBOX_PROPS="
  -p PrivateTmp=yes
  -p ProtectSystem=strict
  -p ProtectHome=tmpfs
  -p ProtectKernelModules=yes
  -p ProtectControlGroups=yes
  -p ReadWritePaths=/meow /etc/meow-lemp /etc/logrotate.d -/var/lib/meow-lemp/acme
"

# 1. Plain useradd inside the helper sandbox must fail.
if systemd-run --wait --pipe --collect --quiet $SANDBOX_PROPS useradd --system s_direct_fail 2>/dev/null; then
  fail "plain useradd inside helper sandbox unexpectedly succeeded"
else
  pass "plain useradd inside helper sandbox fails"
fi

# 2. meow isolation account add succeeds through systemd-run inside the sandbox.
out=$(systemd-run --wait --pipe --collect --quiet $SANDBOX_PROPS \
  systemd-run --wait --pipe --collect --quiet /usr/local/bin/meow isolation account add proof.test 2>&1)
rc=$?
if [ $rc -eq 0 ] && id s_proof_test >/dev/null 2>&1; then
  pass "account add via systemd-run creates s_proof_test ($out)"
else
  fail "account add via systemd-run failed (rc=$rc): $out"
fi

# 3. Leave a file in host /tmp owned by s_proof_test.
su -s /bin/sh s_proof_test -c 'touch /tmp/proof-leftover' || true
if [ -f /tmp/proof-leftover ]; then
  pass "host /tmp leftover file created as s_proof_test"
else
  fail "could not create host /tmp leftover file"
fi

# 4. meow isolation account remove deletes the user and the host /tmp file.
if systemd-run --wait --pipe --collect --quiet $SANDBOX_PROPS \
  systemd-run --wait --pipe --collect --quiet /usr/local/bin/meow isolation account remove proof.test; then
  if ! id s_proof_test >/dev/null 2>&1; then
    pass "account remove via systemd-run deleted s_proof_test"
  else
    fail "s_proof_test still exists after account remove"
  fi
  if [ ! -e /tmp/proof-leftover ]; then
    pass "host /tmp leftover file removed"
  else
    fail "host /tmp leftover file still exists"
  fi
else
  fail "account remove via systemd-run failed"
fi

[ $fails -eq 0 ]
