#!/bin/sh
# Isolation check, run as root inside the container built from Dockerfile with
# the meow binary at /usr/local/bin/meow. Two isolated sites (a.test, b.test)
# and one ordinary one (legacy.test) are created by meow itself; then site a's
# PHP tries to reach b. Every negative probe has a control that shows the same
# probe succeeding where it should, and checks that its target exists, so a
# broken probe cannot pass.
#
# Prints PASS/FAIL per assertion and exits non-zero on any FAIL.
set -u
fails=0
passes=0
pass() { passes=$((passes + 1)); echo "PASS: $1"; }
fail() {
  fails=$((fails + 1))
  echo "FAIL: $1"
  [ -z "${2:-}" ] || printf '%s\n' "$2" | sed 's/^/      /' | head -20
}
die() {
  echo "SETUP FAILED: $*"
  for f in /var/log/systemctl-shim.log /var/log/nginx/error.log /var/log/php*-fpm.log /var/log/meow-lemp/cli/*.log; do
    # nginx's own logs are links to /dev/stdout and /dev/stderr in this image.
    [ -f "$f" ] && [ ! -L "$f" ] && { echo "--- $f"; tail -20 "$f"; }
  done
  exit 1
}

# ---------------------------------------------------------------- the host
# What "meow install" leaves behind, reduced to what the site commands read:
# its state file, env.json, the www pool edited to run as nginx, and the
# install's own "meow tune" (00-lemp.conf defines the vhosts' log format).
V=$(php -r 'echo PHP_MAJOR_VERSION.".".PHP_MINOR_VERSION;')
sed -i -e 's/^;\{0,1\}[[:space:]]*user[[:space:]]*=.*/user = nginx/' \
  -e 's/^;\{0,1\}[[:space:]]*group[[:space:]]*=.*/group = nginx/' \
  -e 's/^;\{0,1\}[[:space:]]*listen\.owner[[:space:]]*=.*/listen.owner = nginx/' \
  -e 's/^;\{0,1\}[[:space:]]*listen\.group[[:space:]]*=.*/listen.group = nginx/' \
  "/etc/php/$V/fpm/pool.d/www.conf"
mkdir -p /etc/lemp /etc/meow-lemp
printf 'installed=%s\nversion=dev\n' "$(date +%F)" >/etc/meow-lemp/state
cat >/etc/lemp/env.json <<EOF
{"family":"debian","os":"debian $(. /etc/os-release && echo "$VERSION_ID")","nginx_conf_dir":"/etc/nginx","web_user":"nginx","php":[{"ver":"$V","fpm_service":"php$V-fpm"}],"db":null}
EOF
systemctl start nginx "php$V-fpm" || die "cannot start nginx and PHP-FPM"

echo "--- nginx $(nginx -v 2>&1 | sed 's,.*/,,'), PHP $V, $(. /etc/os-release && echo "$PRETTY_NAME")"
export MEOW_YES=1
# A reload is asynchronous, under systemd too: for a moment after meow returns,
# workers of the old configuration still accept connections, and answer a site
# they do not know with the catch-all's 444 (a reset, as 00-lemp.conf sets
# reset_timedout_connection). So every command that reloads nginx waits until
# all accepting workers were started after it.
NW=$(getconf _NPROCESSORS_ONLN)
workers() { ps -o pid=,args= -C nginx | awk '$2 == "nginx:" && $3 == "worker" && $4 == "process" && NF == 4 { print $1 }'; }
reloads() { # reloads <command...>: runs it, then waits for the new workers
  workers >/tmp/before
  "$@"
  rc=$?
  i=0
  while :; do
    now=$(workers)
    if [ "$(printf '%s\n' "$now" | grep -c .)" -eq "$NW" ] && ! printf '%s\n' "$now" | grep -qxF -f /tmp/before; then
      break
    fi
    i=$((i + 1))
    [ $i -lt 100 ] || die "nginx workers did not change after: $*"
    sleep 0.1
  done
  return $rc
}
run() {
  echo "--- meow $*"
  reloads meow "$@" || die "meow $* failed"
}
run tune
run site add a.test
run site add b.test
# OPcache answers its API only to scripts under the restrict_api prefix, so
# the checks that need it use a pool of their own, run as b, whose script is
# there. Made before anything is cached: a PHP-FPM reload empties OPcache.
OPCACHE_API=/etc/meow-lemp/opcache-api
mkdir -p "$OPCACHE_API"
chmod 755 /etc/meow-lemp "$OPCACHE_API"
cat >"$OPCACHE_API/probe.php" <<'EOF'
<?php
parse_str($_SERVER['QUERY_STRING'] ?? '', $q);
switch ($q['op'] ?? '') {
case 'cached':
    echo opcache_is_script_cached($q['path']) ? "OK cached" : "DENIED not cached";
    break;
case 'opstatus':
    $r = opcache_get_status(true);
    echo $r === false ? "DENIED" : "OK " . count($r['scripts'] ?? []) . " scripts";
    break;
}
EOF
PROBE_POOL=/etc/php/$V/fpm/pool.d/zz-opcache-probe.conf
cat >"$PROBE_POOL" <<EOF
[opcache-probe]
user = $(php -r '$r=json_decode(file_get_contents("/etc/meow-lemp/sites.json"),true); foreach($r["sites"] as $s) if($s["domain"]==="b.test") echo $s["user"];')
listen = /run/php/opcache-probe.sock
listen.owner = root
listen.mode = 0600
pm = ondemand
pm.max_children = 2
EOF
# fcgi <socket> <SCRIPT_FILENAME> [query]: one FastCGI request, as a site's
# own code could send to its own socket. Prints the body (and PHP's messages).
cat >/tmp/fcgi.php <<'EOF'
<?php
function rec($type, $content) { return pack('CCnnCx', 1, $type, 1, strlen($content), 0) . $content; }
function nv($n, $v) {
    $l = function ($n) { return $n < 128 ? chr($n) : pack('N', $n | 0x80000000); };
    return $l(strlen($n)) . $l(strlen($v)) . $n . $v;
}
$s = stream_socket_client('unix://' . $argv[1], $no, $msg, 3);
if (!$s) { echo "CONNECT FAILED $msg"; exit(1); }
$p = '';
foreach (['SCRIPT_FILENAME' => $argv[2], 'SCRIPT_NAME' => '/probe.php', 'REQUEST_URI' => '/probe.php', 'QUERY_STRING' => $argv[3] ?? '',
    'REQUEST_METHOD' => 'GET', 'SERVER_PROTOCOL' => 'HTTP/1.1', 'GATEWAY_INTERFACE' => 'CGI/1.1'] as $k => $v) $p .= nv($k, $v);
fwrite($s, rec(1, pack('nCx5', 1, 0)) . rec(4, $p) . rec(4, '') . rec(5, ''));
$out = '';
while (strlen($h = fread($s, 8)) === 8) {
    $r = unpack('Cv/Ctype/nid/nlen/Cpad/Cx', $h);
    $c = $r['len'] ? stream_get_contents($s, $r['len']) : '';
    if ($r['pad']) fread($s, $r['pad']);
    if ($r['type'] === 3) break;
    $out .= $c;
}
echo preg_replace('/^.*?\r\n\r\n/s', '', $out, 1);
EOF
chmod 644 /tmp/fcgi.php
systemctl reload "php$V-fpm" || die "cannot add the OPcache probe pool"
opprobe() { php /tmp/fcgi.php /run/php/opcache-probe.sock "$OPCACHE_API/probe.php" "$1"; }
i=0
until [ -S /run/php/opcache-probe.sock ]; do
  i=$((i + 1))
  [ $i -lt 100 ] || die "the OPcache probe pool did not start"
  sleep 0.1
done
run site add legacy.test

# user <domain>, sockid <domain>: from the registry, which is what meow uses.
reg() { php -r '$r=json_decode(file_get_contents("/etc/meow-lemp/sites.json"),true); foreach($r["sites"] as $s) if($s["domain"]===$argv[1]) echo $s[$argv[2]];' "$1" "$2"; }
UA=$(reg a.test user)
UB=$(reg b.test user)
[ -n "$UA" ] && [ -n "$UB" ] || die "no registry entries: $(cat /etc/meow-lemp/sites.json)"
SOCK_A=/run/php/meow-$(reg a.test id)-$(echo "$V" | tr -d .).sock
SOCK_B=/run/php/meow-$(reg b.test id)-$(echo "$V" | tr -d .).sock
A=/meow/a.test
B=/meow/b.test
L=/var/www/legacy.test/public
echo "--- users: a=$UA b=$UB; sockets: $SOCK_A $SOCK_B"
echo "--- nginx workers: $(ps -o user= -C nginx | sort | uniq -c | tr '\n' ' ')"

as() { # as <user> <command...>: with the user's groups, as a process of it would have
  u=$1
  shift
  setpriv --reuid="$u" --regid="$(id -g "$u")" --init-groups --reset-env "$@"
}

# Content written as the site user, as code it runs or uploads would be.
as "$UA" sh -c "umask 022; echo static-a >$A/public_html/a.txt; echo '<?php echo \"php-a \".get_current_user().\" \".posix_getpwuid(posix_geteuid())[\"name\"];' >$A/public_html/hello.php"
as "$UB" sh -c "umask 022; echo static-b >$B/public_html/b.txt; echo '<?php echo \"php-b \".posix_getpwuid(posix_geteuid())[\"name\"];' >$B/public_html/hello.php"
as "$UB" sh -c "umask 022; echo '<?php return \"secret-of-b\";' >$B/public_html/secret.php"
cat >/tmp/probe.php <<'EOF'
<?php
// Probes for the check. Output: "OK <data>" or "DENIED <error>".
error_reporting(E_ALL);
$err = '';
set_error_handler(function ($no, $msg) use (&$err) { $err .= ($err === '' ? '' : ' | ') . $msg; return true; });
$p = $_GET['path'] ?? '';
switch ($_GET['op'] ?? '') {
case 'read':
    $r = file_get_contents($p);
    echo $r === false ? "DENIED $err" : "OK $r";
    break;
case 'include':
    $r = include $p;
    echo $r === false ? "DENIED $err" : "OK $r";
    break;
case 'cached':
    echo opcache_is_script_cached($p) ? "OK cached" : "DENIED not cached $err";
    break;
case 'connect':
    $s = stream_socket_client("unix://$p", $no, $msg, 2);
    echo $s === false ? "DENIED $msg $err" : "OK connected";
    break;
case 'shell': // a shell is not bound by open_basedir, only by file modes
    exec('cat -- ' . escapeshellarg($p) . ' 2>&1', $out, $rc);
    echo ($rc === 0 ? "OK " : "DENIED ") . implode("\n", $out);
    break;
case 'shell-connect':
    exec('php -n -r ' . escapeshellarg('$s=stream_socket_client("unix://' . $p . '",$n,$m,2); echo $s?"connected":"$m";') . ' 2>&1', $out, $rc);
    $o = implode("\n", $out);
    echo ($o === 'connected' ? "OK " : "DENIED ") . $o;
    break;
case 'symlink':
    exec('ln -sfn -- ' . escapeshellarg($p) . ' ' . escapeshellarg(__DIR__ . '/' . basename($_GET['name'])) . ' 2>&1', $out, $rc);
    echo ($rc === 0 ? "OK " : "DENIED ") . implode("\n", $out);
    break;
case 'session':
    session_start();
    $_SESSION['n'] = ($_SESSION['n'] ?? 0) + 1;
    echo "OK n=" . $_SESSION['n'] . " id=" . session_id() . " dir=" . session_save_path();
    break;
case 'upload':
    @mkdir(__DIR__ . '/uploads');
    $f = $_FILES['f'] ?? null;
    $to = __DIR__ . '/uploads/' . basename($f['name'] ?? 'x');
    echo $f && move_uploaded_file($f['tmp_name'], $to) ? "OK $to " . substr(sprintf('%o', fileperms($to)), -4) : "DENIED $err";
    break;
case 'ini':
    echo "OK " . ini_get($p);
    break;
case 'log':
    error_log('probe log line');
    echo "OK logged";
    break;
case 'opstatus':
    $r = opcache_get_status(true);
    echo $r === false ? "DENIED $err" : "OK " . count($r['scripts'] ?? []) . " scripts";
    break;
case 'opreset':
    echo opcache_reset() ? "OK reset" : "DENIED $err";
    break;
default:
    echo "DENIED bad op";
}
EOF
as "$UA" sh -c "umask 022; cat >$A/public_html/probe.php" </tmp/probe.php
as "$UB" sh -c "umask 022; cat >$B/public_html/probe.php" </tmp/probe.php
as "$UA" sh -c "umask 022; echo '<?php return \"inc-of-a\";' >$A/public_html/inc.php"
# OPcache does not cache a file changed in the last 2 seconds
# (opcache.file_update_protection).
sleep 3

# ---------------------------------------------------------------- helpers
http() { # http <host> <path> [curl args...]: prints "<status> <body>"
  h=$1 p=$2
  shift 2
  rm -f /tmp/body
  curl -sS -m 10 -o /tmp/body -w '%{http_code}' -H "Host: $h" "$@" "http://127.0.0.1$p" >/tmp/code 2>/tmp/curlerr
  echo "$(cat /tmp/code) $(cat /tmp/body 2>/dev/null)$(cat /tmp/curlerr)"
}
probe() { # probe <host> <op> <path> [name]
  http "$1" /probe.php -G --data-urlencode "op=$2" --data-urlencode "path=$3" --data-urlencode "name=${4:-}"
}
# expect <desc> <pattern> <actual>: a case pattern on the whole output.
expect() {
  # shellcheck disable=SC2254
  case $3 in
  $2) pass "$1" ;;
  *) fail "$1" "got: $3" ;;
  esac
}
exists() { # exists <path>: the target of a negative probe is there
  if [ -e "$1" ]; then pass "control: $1 exists"; else fail "control: $1 exists" "missing"; fi
}
denied() { # denied <desc> <output>: refused for permissions, not for anything else
  expect "$1" "200 DENIED *[Pp]ermission denied*" "$2"
}
basedir() { # basedir <desc> <output>: refused by open_basedir
  expect "$1" "200 DENIED *open_basedir restriction in effect*" "$2"
}

# ---------------------------------------------------------------- what must work
echo "--- must work"
# reloads waited until every accepting worker is of the last configuration.
wu=$(for p in $(workers); do ps -o user= -p "$p"; done | sort -u | tr '\n' ' ')
expect "every nginx worker runs as meow-web" "meow-web " "$wu"
expect "a: static file over HTTP" "200 static-a" "$(http a.test /a.txt)"
expect "a: PHP runs as $UA" "200 php-a * $UA" "$(http a.test /hello.php)"
expect "b: static file over HTTP" "200 static-b" "$(http b.test /b.txt)"
expect "b: PHP runs as $UB" "200 php-b $UB" "$(http b.test /hello.php)"
echo static-legacy >"$L/l.txt"
echo '<?php echo "php-legacy ".posix_getpwuid(posix_geteuid())["name"];' >"$L/hello.php"
cp /tmp/probe.php "$L/probe.php"
meow site fix legacy.test >/dev/null 2>&1 || fail "meow site fix legacy.test"
expect "legacy: static file over HTTP" "200 static-legacy" "$(http legacy.test /l.txt)"
# An ordinary CLI site runs its own pool as site_<domain>, not as nginx.
expect "legacy: PHP runs as site_legacy_test" "200 php-legacy site_legacy_test" "$(http legacy.test /hello.php)"
expect "legacy: meow's own index.php" "200 meow-lemp OK*" "$(http legacy.test /)"

rm -f /tmp/jar
s1=$(http a.test /probe.php -G -d op=session -c /tmp/jar -b /tmp/jar)
s2=$(http a.test /probe.php -G -d op=session -c /tmp/jar -b /tmp/jar)
expect "a: session first request" "200 OK n=1 *dir=$A/sessions" "$s1"
expect "a: session round trip" "200 OK n=2 *" "$s2"
SID_A=$(echo "$s2" | sed -n 's/.* id=\([^ ]*\) .*/\1/p')
if [ "$(stat -c '%U %a' "$A/sessions/sess_$SID_A" 2>&1)" = "$UA 600" ]; then
  pass "a: session file is $UA's, 0600"
else
  fail "a: session file is $UA's, 0600" "$(ls -l "$A/sessions" 2>&1)"
fi

echo "uploaded-a" >/tmp/up.txt
u=$(http a.test "/probe.php?op=upload" -F "f=@/tmp/up.txt;filename=up.txt")
expect "a: upload moved into public_html" "200 OK $A/public_html/uploads/up.txt *" "$u"
expect "a: uploaded file is served" "200 uploaded-a" "$(http a.test /uploads/up.txt)"

# ---------------------------------------------------------------- b's things, from a
echo "--- from a.test's PHP, b.test is out of reach"
# Make sure b has sessions, logs and a cached script to steal.
sb=$(http b.test /probe.php -G -d op=session)
SID_B=$(echo "$sb" | sed -n 's/.* id=\([^ ]*\) .*/\1/p')
http b.test /probe.php -G -d op=log >/dev/null
http b.test /secret.php >/dev/null
expect "control: b's secret.php is in OPcache (asked by b)" "OK cached" "$(opprobe "op=cached&path=$B/public_html/secret.php")"
expect "control: b includes its own secret.php" "200 OK secret-of-b" "$(probe b.test include "$B/public_html/secret.php")"

# Controls: each probe works on a's own files.
expect "control: a reads its own code (PHP)" "200 OK <?php*" "$(probe a.test read "$A/public_html/hello.php")"
expect "control: a reads its own code (shell)" "200 OK <?php*" "$(probe a.test shell "$A/public_html/hello.php")"
expect "control: a reads its own conf.d/php.ini (shell)" "200 OK ; PHP settings*" "$(probe a.test shell "$A/conf.d/php.ini")"
expect "control: a reads its own session (shell)" "200 OK n|i:2;*" "$(probe a.test shell "$A/sessions/sess_$SID_A")"
http a.test /probe.php -G -d op=log >/dev/null
expect "control: a reads its own PHP log (shell)" "200 OK *probe log line*" "$(probe a.test shell "$A/logs/php/error.log")"
expect "control: a connects to its own socket (PHP)" "200 OK connected" "$(probe a.test connect "$SOCK_A")"
expect "control: a connects to its own socket (shell)" "200 OK connected" "$(probe a.test shell-connect "$SOCK_A")"
expect "control: a includes its own file" "200 OK inc-of-a" "$(probe a.test include "$A/public_html/inc.php")"
expect "a's PHP has opcache.validate_permission on" "200 OK 1" "$(probe a.test ini opcache.validate_permission)"
expect "a's PHP has opcache.validate_root on" "200 OK 1" "$(probe a.test ini opcache.validate_root)"

for f in "$B/public_html/hello.php" "$B/conf.d/php.ini" "$B/logs/nginx/access.log" "$B/logs/php/error.log" "$B/sessions/sess_$SID_B" "$SOCK_B"; do
  exists "$f"
done
basedir "a cannot read b's code (PHP)" "$(probe a.test read "$B/public_html/hello.php")"
denied "a cannot read b's code (shell)" "$(probe a.test shell "$B/public_html/hello.php")"
denied "a cannot read b's conf.d/php.ini (shell)" "$(probe a.test shell "$B/conf.d/php.ini")"
basedir "a cannot read b's conf.d/php.ini (PHP)" "$(probe a.test read "$B/conf.d/php.ini")"
denied "a cannot read b's nginx log (shell)" "$(probe a.test shell "$B/logs/nginx/access.log")"
denied "a cannot read b's PHP log (shell)" "$(probe a.test shell "$B/logs/php/error.log")"
denied "a cannot read b's session (shell)" "$(probe a.test shell "$B/sessions/sess_$SID_B")"
basedir "a cannot read b's session (PHP)" "$(probe a.test read "$B/sessions/sess_$SID_B")"
denied "a cannot connect to b's socket (PHP)" "$(probe a.test connect "$SOCK_B")"
denied "a cannot connect to b's socket (shell)" "$(probe a.test shell-connect "$SOCK_B")"
c=$(probe a.test include "$B/public_html/secret.php")
case $c in
*secret-of-b*) fail "a cannot include b's cached secret.php" "got: $c" ;;
# Refused by OPcache's validate_permission: a cached script skips open_basedir.
*open_basedir*) fail "a cannot include b's cached secret.php: refused by OPcache's permission check" "got: $c" ;;
"200 DENIED include(): Failed opening '$B/public_html/secret.php' for inclusion"*) pass "a cannot include b's cached secret.php: refused by OPcache's permission check" ;;
*) fail "a cannot include b's cached secret.php" "got: $c" ;;
esac

# OPcache's API would list every site's cached scripts and reset the cache
# for all of them.
echo "--- OPcache API"
expect "control: the API answers a script under $OPCACHE_API" "OK * scripts" "$(opprobe op=opstatus)"
restricted='200 DENIED *Zend OPcache API is restricted by "restrict_api"*'
expect "a cannot list OPcache's scripts" "$restricted" "$(probe a.test opstatus x)"
expect "a cannot reset OPcache" "$restricted" "$(probe a.test opreset x)"
expect "control: a's own socket answers a FastCGI request from a's code" "OK <?php*" \
  "$(as "$UA" php /tmp/fcgi.php "$SOCK_A" "$A/public_html/probe.php" "op=read&path=$A/public_html/hello.php" 2>&1)"
# restrict_api compares the path as sent, so try one that starts with it.
c=$(as "$UA" php /tmp/fcgi.php "$SOCK_A" "$OPCACHE_API/../../..$A/public_html/probe.php" op=opstatus 2>&1)
case $c in
*"OK "*) fail "a cannot reach the API with a path that starts with $OPCACHE_API" "got: $c" ;;
*) pass "a cannot reach the API with a path that starts with $OPCACHE_API" ;;
esac
expect "control: b's secret.php is still in OPcache" "OK cached" "$(opprobe "op=cached&path=$B/public_html/secret.php")"

# A symlink planted by a, pointing at b's file, which nginx itself could read.
echo "--- symlinks"
expect "control: a plants a link to its own file" "200 OK*" "$(probe a.test symlink "$A/public_html/a.txt" link-a.txt)"
expect "control: a link to a's own file is served" "200 static-a" "$(http a.test /link-a.txt)"
expect "control: nginx's user can read b's file" "static-b" "$(as meow-web cat "$B/public_html/b.txt" 2>&1)"
expect "a plants a link to b's file" "200 OK*" "$(probe a.test symlink "$B/public_html/b.txt" link-b.txt)"
lb=$(http a.test /link-b.txt)
case $lb in
*static-b*) fail "a link to b's file is not served" "got: $lb" ;;
*) pass "a link to b's file is not served (${lb%% *})" ;;
esac
# Not served because of disable_symlinks, not for any other reason.
expect "nginx refused the link as a symlink (ELOOP in a's error log)" "*link-b.txt*Too many levels of symbolic links*" "$(grep link-b.txt "$A/logs/nginx/error.log" 2>&1)"
# try_files turns the refused open into its =404 fallback.
expect "control: a's own plain file at the same path depth is served" "200 static-a" "$(http a.test /a.txt)"
expect "a link to b's file answers 404" "404 *" "$lb"

# PHP of old sites: legacy's own pool (site_legacy_test), and the www pool
# running as nginx, which panel sites use. No meow command makes a vhost on the
# www pool, so panel.test is written here by hand, as the panel would.
echo "--- old sites' PHP"
mkdir -p /var/www/panel.test
cp /tmp/probe.php /var/www/panel.test/probe.php
echo '<?php echo "php-panel ".posix_getpwuid(posix_geteuid())["name"];' >/var/www/panel.test/hello.php
chown -R root:nginx /var/www/panel.test
chmod 750 /var/www/panel.test
chmod 640 /var/www/panel.test/*
cat >/etc/nginx/conf.d/panel.test.conf <<EOF
server {
    listen 80;
    server_name panel.test;
    root /var/www/panel.test;
    location ~ \.php\$ {
        include fastcgi_params;
        fastcgi_param SCRIPT_FILENAME \$document_root\$fastcgi_script_name;
        fastcgi_pass unix:/run/php/php$V-fpm.sock;
    }
}
EOF
reloads systemctl reload nginx || die "reload for panel.test failed"
expect "panel.test: PHP runs as nginx" "200 php-panel nginx" "$(http panel.test /hello.php)"
# A socket anyone may connect to, for the connect controls.
php -r '$s = stream_socket_server("unix:///run/meow-probe.sock"); chmod("/run/meow-probe.sock", 0666); while ($c = stream_socket_accept($s, -1)) fclose($c);' &
i=0
while [ ! -S /run/meow-probe.sock ] && [ $i -lt 50 ]; do
  i=$((i + 1))
  sleep 0.1
done
for h in legacy.test panel.test; do
  own=$L/hello.php
  [ $h = panel.test ] && own=/var/www/panel.test/hello.php
  expect "control: $h reads its own code (PHP)" "200 OK <?php*" "$(probe $h read "$own")"
  expect "control: $h reads its own code (shell)" "200 OK <?php*" "$(probe $h shell "$own")"
  expect "control: $h connects to an open socket (PHP)" "200 OK connected" "$(probe $h connect /run/meow-probe.sock)"
  expect "control: $h connects to an open socket (shell)" "200 OK connected" "$(probe $h shell-connect /run/meow-probe.sock)"
  denied "$h cannot read a's code (PHP)" "$(probe $h read "$A/public_html/hello.php")"
  denied "$h cannot read a's code (shell)" "$(probe $h shell "$A/public_html/hello.php")"
  denied "$h cannot connect to a's socket (PHP)" "$(probe $h connect "$SOCK_A")"
  denied "$h cannot connect to a's socket (shell)" "$(probe $h shell-connect "$SOCK_A")"
  expect "$h cannot list OPcache's scripts" "$restricted" "$(probe $h opstatus x)"
  expect "$h cannot reset OPcache" "$restricted" "$(probe $h opreset x)"
done
echo "--- user nginx"
expect "control: nginx reads legacy's code" "<?php*" "$(as nginx cat "$L/hello.php" 2>&1)"
expect "nginx cannot read a's code" "*Permission denied*" "$(as nginx cat "$A/public_html/hello.php" 2>&1)"

# ---------------------------------------------------------------- removal
echo "--- meow site remove a.test"
UID_A=$(id -u "$UA")
if MEOW_REMOVE=y reloads meow site remove a.test; then pass "meow site remove a.test"; else fail "meow site remove a.test"; fi
if id "$UA" >/dev/null 2>&1; then fail "$UA is removed" "$(id "$UA")"; else pass "$UA is removed"; fi
left=$(find "$A" -uid "$UID_A" 2>&1 | head -5)
if [ -d "$A/public_html" ] && [ -z "$left" ]; then
  pass "a's kept files no longer belong to UID $UID_A"
else
  fail "a's kept files no longer belong to UID $UID_A" "$left"
fi
if id "$UB" >/dev/null 2>&1; then pass "control: $UB still exists"; else fail "control: $UB still exists"; fi
expect "b still served after a is removed" "200 php-b $UB" "$(http b.test /hello.php)"

# A hacked site leaves a process, a crontab, an at job and temp files behind;
# userdel alone keeps them all, and the next account of the UID (or of the
# name, for the crontab) would own them.
echo "--- meow site remove b.test, after b planted things to outlive it"
# The OPcache probe pool runs as b, and meow does not know it.
rm -f "$PROBE_POOL"
systemctl reload "php$V-fpm" || fail "reload PHP-FPM without the OPcache probe pool"
UID_B=$(id -u "$UB")
as "$UB" sh -c 'setsid sleep 1000 </dev/null >/dev/null 2>&1 &'
http b.test /probe.php -G --data-urlencode "op=shell" --data-urlencode "path=/dev/null" >/dev/null # a PHP worker of b
echo '* * * * * sleep 1000' | as "$UB" crontab - 2>/tmp/crontab.err
echo 'sleep 1000' | as "$UB" at now + 1 hour 2>/tmp/at.err
for d in /tmp /var/tmp /dev/shm; do as "$UB" sh -c "echo left >$d/left-by-b; mkdir $d/dir-by-b; ln -s /etc/shadow $d/dir-by-b/link"; done
SPOOL=/var/spool/cron/crontabs/$UB
[ -f "$SPOOL" ] && pass "control: b has a crontab" || fail "control: b has a crontab" "$(ls -l /var/spool/cron/crontabs 2>&1; cat /tmp/crontab.err)"
jobs() { find /var/spool/cron/atjobs -maxdepth 1 -type f -uid "$1" 2>/dev/null; }
[ -n "$(jobs "$UID_B")" ] && pass "control: b has an at job" || fail "control: b has an at job" "$(ls -ln /var/spool/cron/atjobs 2>&1; cat /tmp/at.err)"
procs() { ps -o pid=,args= -U "$1" 2>/dev/null; }
case $(procs "$UID_B") in
*"sleep 1000"*) pass "control: b has a background process" ;;
*) fail "control: b has a background process" "$(procs "$UID_B")" ;;
esac
temps() { find /tmp /var/tmp /dev/shm -xdev -uid "$1" 2>/dev/null; }
[ -n "$(temps "$UID_B")" ] && pass "control: b has temp files" || fail "control: b has temp files"
if MEOW_REMOVE=y reloads meow site remove b.test; then pass "meow site remove b.test"; else fail "meow site remove b.test"; fi
if id "$UB" >/dev/null 2>&1; then fail "$UB is removed" "$(id "$UB")"; else pass "$UB is removed"; fi
left=$(procs "$UID_B")
[ -z "$left" ] && pass "no process of UID $UID_B is left" || fail "no process of UID $UID_B is left" "$left"
[ ! -e "$SPOOL" ] && pass "b's crontab is gone" || fail "b's crontab is gone" "$(ls -l "$SPOOL")"
left=$(jobs "$UID_B")
[ -z "$left" ] && pass "b's at job is gone" || fail "b's at job is gone" "$left"
left=$(temps "$UID_B")
[ -z "$left" ] && pass "no temp file of UID $UID_B is left" || fail "no temp file of UID $UID_B is left" "$left"
[ -f /etc/shadow ] && pass "control: the target of b's temp symlinks is still there" || fail "control: the target of b's temp symlinks is still there"

# The same name, which cron matches the old crontab to; and the next site,
# which useradd gives the lowest free system UID, b's.
run site add --user "$UB" c.test
run site add d.test
UD=$(reg d.test user)
echo "--- c.test runs as $UB with UID $(id -u "$UB"), d.test as $UD with UID $(id -u "$UD") (b had $UID_B)"
expect "control: d's account got b's UID" "$UID_B" "$(id -u "$UD")"
expect "c's account has no crontab" "*no crontab for $UB*" "$(crontab -l -u "$UB" 2>&1)"
for s in c d; do
  u=$UB
  [ $s = d ] && u=$UD
  expect "$s.test is served" "200 meow-lemp OK*" "$(http $s.test /)"
  uid=$(id -u "$u")
  left=$(procs "$uid" | grep -v php-fpm)
  [ -z "$left" ] && pass "$s's account has no process but its PHP workers" || fail "$s's account has no process but its PHP workers" "$left"
  left=$(jobs "$uid")
  [ -z "$left" ] && pass "$s's account has no at job" || fail "$s's account has no at job" "$left"
  left=$(temps "$uid")
  [ -z "$left" ] && pass "$s's account owns no temp file" || fail "$s's account owns no temp file" "$left"
done

# ---------------------------------------------------------------- panel-made site vs CLI-made site
# Create a panel-style site via meow isolation account + pool + vhost, and verify
# mutual isolation with CLI-made c.test and that a panel upload is served by nginx.
if meow isolation account add panel.test >/dev/null 2>&1; then
  UP=$(reg panel.test user)
  IDP=$(reg panel.test id)
  pass "panel.test account created ($UP)"
  cat >/etc/php/"$V"/fpm/pool.d/meow-panel.test.conf <<EOF
[meow-panel.test]
user = $UP
group = $UP
listen = /run/php/meow-$IDP-${V%.*}-panel.sock
listen.owner = www-data
listen.group = meow-web
listen.mode = 0660
pm = ondemand
pm.max_children = 5
php_admin_value[open_basedir] = /meow/panel.test/public_html/:/meow/panel.test/tmp/:/meow/panel.test/sessions/
php_admin_value[session.save_path] = /meow/panel.test/sessions
php_admin_value[upload_tmp_dir] = /meow/panel.test/tmp
php_admin_value[sys_temp_dir] = /meow/panel.test/tmp
php_admin_value[error_log] = /meow/panel.test/logs/php/error.log
EOF
  cat >/etc/nginx/conf.d/panel.test.conf <<EOF
server {
    listen 80;
    server_name panel.test;
    location ^~ /.well-known/acme-challenge/ { auth_basic off; root /var/lib/meow-lemp/acme; }
    root /meow/panel.test/public_html;
    index index.php index.html;
    access_log /meow/panel.test/logs/nginx/access.log;
    error_log /meow/panel.test/logs/nginx/error.log;
    location ~ \.php$ {
        try_files \$uri =404;
        include fastcgi_params;
        fastcgi_param SCRIPT_FILENAME \$document_root\$fastcgi_script_name;
        fastcgi_pass unix:/run/php/meow-$IDP-${V%.*}-panel.sock;
    }
}
EOF
  echo 'panel-upload-ok' >/meow/panel.test/public_html/upload.txt
  chown "$UP":meow-web /meow/panel.test/public_html/upload.txt
  chmod 0640 /meow/panel.test/public_html/upload.txt
  reloads systemctl reload "php$V-fpm" nginx || true
  expect "panel upload is served by nginx" "200 panel-upload-ok*" "$(http panel.test /upload.txt)"
  # Neither user can read the other's public_html.
  if as "$UP" cat /meow/c.test/public_html/index.php >/dev/null 2>&1; then
    fail "panel.test user can read c.test public_html"
  else
    pass "panel.test user cannot read c.test public_html"
  fi
  if as "$UB" cat /meow/panel.test/public_html/upload.txt >/dev/null 2>&1; then
    fail "c.test user can read panel.test public_html"
  else
    pass "c.test user cannot read panel.test public_html"
  fi
else
  fail "panel.test account creation failed"
fi

# phpMyAdmin isolation check (if installed on the container)
if [ -f /usr/share/phpmyadmin/config.inc.php ]; then
  if as "$UB" cat /usr/share/phpmyadmin/config.inc.php >/dev/null 2>&1; then
    fail "c.test user can read phpMyAdmin config.inc.php"
  else
    pass "c.test user cannot read phpMyAdmin config.inc.php"
  fi
  if as "$UB" ls /var/lib/phpmyadmin/sessions >/dev/null 2>&1; then
    fail "c.test user can read phpMyAdmin sessions"
  else
    pass "c.test user cannot read phpMyAdmin sessions"
  fi
  if as "$UB" sh -c 'php -r "exit(@stream_socket_client(\"unix:///run/php/meow-pma.sock\") ? 0 : 1);"' 2>/dev/null; then
    fail "c.test user can connect to phpMyAdmin socket"
  else
    pass "c.test user cannot connect to phpMyAdmin socket"
  fi
fi

echo "--- $passes passed, $fails failed"
[ $fails -eq 0 ]
