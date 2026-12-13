//lint:file-ignore ST1005 error texts are mandated verbatim by the bash oracle (init/modules/tune.sh)

package tune

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"meow/internal/core/stack/db"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/php"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
)

// Distro is what Applier needs from the distro adapter.
type Distro interface {
	DBConfFile(engine string) string
	DBConfInclude(ctx context.Context, cnf string) error
	PHPPoolFile(ver string) string
	PHPFPMService(ver string) string
}

// Applier writes the sized configuration (port of init/modules/tune.sh).
// DB and nginx settings go in files meow owns; the PHP-FPM pool settings are
// edited in place in the pool file.
type Applier struct {
	D           Distro
	Server      *db.Server // nil = no database; named Server because the method DB would clash with a field DB
	PHPVersions []string
	Ini         php.Ini
	Layout      nginx.Layout // Layout.Dir is final (build it with nginx.At(root)); the zero Layout is /etc/nginx
	Txn         *txn.Txn
	UI          *ui.UI
	Runner      sys.Runner
	Root        string
	Storage     string // ssd|hdd; anything but hdd is ssd
}

// DB ports tune_db.
func (a Applier) DB(ctx context.Context, in Inputs, p Plan) error {
	if a.Server == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("tune database: %w", err)
	}
	engine, service := a.Server.Engine, a.Server.Service
	if a.UI.DrySkip("would restart " + service) {
		return nil
	}
	cnf := filepath.Join(a.Root, a.D.DBConfFile(engine))
	ioc, iocm := 2000, 4000
	if a.Storage == "hdd" {
		ioc, iocm = 200, 400
	}
	thr := clamp(in.CPUs, 4, 8)
	redo := fmt.Sprintf("innodb_log_file_size = %dM", p.DBLog)
	if engine == "mysql" { // MySQL >= 8.0.30 sizes the redo log with innodb_redo_log_capacity
		redo = fmt.Sprintf("innodb_redo_log_capacity = %dM", p.DBLog)
	}
	role := roleOf(in)
	body := fmt.Sprintf(`# managed by lemp: sized for %d MB RAM, %d CPU, role %s. 'meow tune' rewrites this file.
[mysqld]
character-set-server = utf8mb4
collation-server = utf8mb4_unicode_ci

innodb_buffer_pool_size = %dM
%s
innodb_io_capacity = %d
innodb_io_capacity_max = %d
innodb_read_io_threads = %d
innodb_write_io_threads = %d

max_connections = %d
thread_cache_size = %d
table_open_cache = %d
tmp_table_size = %dM
max_heap_table_size = %dM
max_allowed_packet = 128M

slow_query_log = 1
long_query_time = 2
`, in.RAMMB, in.CPUs, role, p.DBPool, redo, ioc, iocm, thr, thr, p.DBConn, p.DBThreadCache, p.DBTables, p.DBTmp, p.DBTmp)

	// The lock covers the include edit too; ApplyConfig re-enters it and
	// keeps it through the rollback restart.
	ctx, release, err := a.Txn.Lock(ctx)
	if err != nil {
		return fmt.Errorf("tune database: %w", err)
	}
	defer release()
	if err := a.D.DBConfInclude(ctx, a.D.DBConfFile(engine)); err != nil {
		return fmt.Errorf("tune database: %w", err)
	}

	a.UI.Info("Restarting %s with the tuned settings", service)
	want, got, n := p.DBPool, "", 0
	err = db.ApplyConfig(ctx, db.ConfigChange{
		Path: cnf, Body: []byte(body), Txn: a.Txn,
		Restart: func(ctx context.Context) error {
			return a.quiet(ctx, "systemctl", "restart", service)
		},
		Probe: func(ctx context.Context) (bool, error) {
			got = a.Server.Scalar(ctx, "SELECT @@innodb_buffer_pool_size/1048576")
			got, _, _ = strings.Cut(got, ".")
			var ok bool
			n, ok = atoiDigits(got)
			// accept the server's chunk rounding (within 10%); anything else means the file was not read
			return ok && n*100 >= want*90 && n*100 <= want*110, nil
		},
		BeforeRollback: func(ctx context.Context) {
			shown := got
			if shown == "" {
				shown = "unknown"
			}
			a.UI.Warn("%s did not take the tuning (buffer pool: '%s', wanted %d MB). Restoring the previous settings.", engine, shown, want)
			_ = a.quiet(ctx, "journalctl", "-u", service, "-n", "20", "--no-pager")
		},
	})
	rerr, notTaken := db.RolledBack(err)
	switch {
	case err == nil:
		a.UI.OK("InnoDB buffer pool is %d MB", n)
		return nil
	case !notTaken:
		return fmt.Errorf("tune database: %w", err)
	}
	e := fmt.Errorf("Database tuning failed and was rolled back (details: %s).", a.UI.LogPath())
	if rerr != nil {
		e = errors.Join(e, fmt.Errorf("rollback: %w", rerr))
	}
	return e
}

// quiet runs a command, appending its output to the log only.
func (a Applier) quiet(ctx context.Context, name string, args ...string) error {
	res, err := a.Runner.Run(ctx, sys.Cmd{Name: name, Args: args})
	a.UI.LogOutput(res.Stdout)
	a.UI.LogOutput(res.Stderr)
	return err
}

var reDigits = regexp.MustCompile(`^[0-9]+$`)

func atoiDigits(s string) (int, bool) {
	if !reDigits.MatchString(s) {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

// PHP ports tune_php for every version in PHPVersions.
func (a Applier) PHP(ctx context.Context, in Inputs, p Plan) error {
	for _, v := range a.PHPVersions {
		if v == "" {
			continue
		}
		if err := a.phpOne(ctx, v, in, p); err != nil {
			return err
		}
	}
	return nil
}

func (a Applier) phpOne(ctx context.Context, v string, in Inputs, p Plan) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("tune PHP-FPM %s: %w", v, err)
	}
	pool := filepath.Join(a.Root, a.D.PHPPoolFile(v))
	ini := a.Ini.File(v, "tuning")
	if a.UI.DrySkip("would restart " + a.D.PHPFPMService(v)) {
		return nil
	}
	if st, err := os.Stat(pool); err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("Cannot find %s - is PHP %s installed?", pool, v)
	}
	pm := in.PM
	if pm == "" {
		pm = p.PMDefault
	}
	if err := a.Txn.Begin(ctx, pool, ini); err != nil {
		return fmt.Errorf("tune PHP-FPM %s: snapshot config: %w", v, err)
	}
	fail := func(err error) error {
		return fmt.Errorf("tune PHP-FPM %s: %w", v, errors.Join(err, a.Txn.Rollback()))
	}
	kv := [][2]string{{"pm", pm}, {"pm.max_children", strconv.Itoa(p.FPMMax)}}
	if pm == "dynamic" {
		kv = append(kv,
			[2]string{"pm.start_servers", strconv.Itoa(p.FPMStart)},
			[2]string{"pm.min_spare_servers", strconv.Itoa(p.FPMMinSP)},
			[2]string{"pm.max_spare_servers", strconv.Itoa(p.FPMMaxSP)})
	}
	kv = append(kv, [2]string{"pm.process_idle_timeout", "10s"}, [2]string{"pm.max_requests", "500"}, [2]string{"catch_workers_output", "yes"})
	for _, e := range kv {
		if err := php.SetKey(pool, e[0], e[1]); err != nil {
			return fail(err)
		}
	}
	body := fmt.Sprintf(`; managed by lemp: performance and hardening (99-lemp.ini loads after this and wins)
opcache.enable=1
opcache.memory_consumption=%d
opcache.interned_strings_buffer=16
opcache.max_accelerated_files=20000
opcache.validate_timestamps=1
opcache.revalidate_freq=2
realpath_cache_size=4096k
realpath_cache_ttl=600
expose_php=Off
display_errors=Off
log_errors=On
zend.exception_ignore_args=On
session.use_strict_mode=1
session.use_only_cookies=1
session.cookie_httponly=1
`, p.OPC)
	if err := os.MkdirAll(filepath.Dir(ini), 0o755); err != nil {
		return fail(err)
	}
	if err := sys.WriteFile(ini, []byte(body), 0o644); err != nil {
		return fail(err)
	}
	if err := a.Txn.Commit(ctx, true, "php-fpm:"+v); err != nil {
		return fmt.Errorf("tune PHP-FPM %s: %w", v, err)
	}
	a.UI.OK("PHP-FPM %s: %s, up to %d workers, OPcache %d MB", v, pm, p.FPMMax, p.OPC)
	return nil
}

const nginxTuneConf = `# managed by lemp: http-level tuning (nginx.org's nginx.conf includes conf.d/*.conf)
server_tokens off;
fastcgi_hide_header X-Powered-By;

tcp_nopush on;
tcp_nodelay on;
reset_timedout_connection on;
client_header_timeout 15s;
client_body_timeout 60s;
send_timeout 60s;
client_body_buffer_size 128k;
large_client_header_buffers 4 16k;

# larger FastCGI buffers: big cookies and headers (Laravel, WordPress)
fastcgi_buffer_size 32k;
fastcgi_buffers 16 16k;

open_file_cache max=2000 inactive=60s;
open_file_cache_valid 60s;
open_file_cache_min_uses 2;
open_file_cache_errors on;

gzip on;
gzip_vary on;
gzip_proxied any;
gzip_comp_level 5;
gzip_min_length 1024;
gzip_types text/plain text/css text/xml text/javascript application/javascript application/json
    application/xml application/rss+xml application/atom+xml application/wasm image/svg+xml
    font/ttf font/otf application/vnd.ms-fontobject;

log_format meow_json escape=json '{'
    '"time":"$time_iso8601",'
    '"host":"$host",'
    '"remote_addr":"$remote_addr",'
    '"x_forwarded_for":"$http_x_forwarded_for",'
    '"method":"$request_method",'
    '"uri":"$request_uri",'
    '"status":$status,'
    '"bytes":$body_bytes_sent,'
    '"request_time":$request_time,'
    '"upstream_time":"$upstream_response_time",'
    '"upstream_addr":"$upstream_addr",'
    '"referer":"$http_referer",'
    '"user_agent":"$http_user_agent",'
    '"request_id":"$request_id",'
    '"scheme":"$scheme",'
    '"protocol":"$server_protocol"'
'}';
`

var (
	reWorkerConn = regexp.MustCompile(`^([ \t\n\v\f\r]*worker_connections[ \t\n\v\f\r]+)[0-9]+;`)
	reRlimit     = regexp.MustCompile(`^[ \t\n\v\f\r]*worker_rlimit_nofile`)
	reWorkerProc = regexp.MustCompile(`^[ \t\n\v\f\r]*worker_processes`)
)

// editNginxMain ports the two sed edits of tune_nginx: the worker_connections
// number, and a worker_rlimit_nofile line after the first worker_processes
// line when none exists.
func editNginxMain(s string, conn int) string {
	ls := strings.Split(s, "\n")
	have := false
	for i, l := range ls {
		ls[i] = reWorkerConn.ReplaceAllString(l, "${1}"+strconv.Itoa(conn)+";")
		if reRlimit.MatchString(l) {
			have = true
		}
	}
	if !have {
		for i, l := range ls {
			if reWorkerProc.MatchString(l) {
				out := append([]string(nil), ls[:i+1]...)
				out = append(out, fmt.Sprintf("worker_rlimit_nofile %d;", conn*2))
				ls = append(out, ls[i+1:]...)
				break
			}
		}
	}
	return strings.Join(ls, "\n")
}

// Nginx ports tune_nginx.
func (a Applier) Nginx(ctx context.Context, in Inputs, p Plan) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("tune nginx: %w", err)
	}
	if a.UI.DrySkip("would reload nginx") {
		return nil
	}
	conf, main := a.Layout.TuneConf(), a.Layout.MainConf()
	if err := a.Txn.Begin(ctx, conf, main); err != nil {
		return fmt.Errorf("tune nginx: snapshot config: %w", err)
	}
	fail := func(err error) error {
		return fmt.Errorf("tune nginx: %w", errors.Join(err, a.Txn.Rollback()))
	}
	if err := os.MkdirAll(filepath.Dir(conf), 0o755); err != nil {
		return fail(err)
	}
	if err := sys.WriteFile(conf, []byte(nginxTuneConf), 0o644); err != nil {
		return fail(err)
	}
	// main-context settings cannot live in conf.d: adjust the two numbers in nginx.conf itself
	st, err := os.Stat(main)
	if err != nil {
		return fail(err)
	}
	b, err := os.ReadFile(main)
	if err != nil {
		return fail(err)
	}
	if err := sys.WriteFile(main, []byte(editNginxMain(string(b), p.NgxConn)), st.Mode().Perm()); err != nil {
		return fail(err)
	}
	if err := a.Txn.Commit(ctx, false, "nginx"); err != nil {
		return fmt.Errorf("tune nginx: %w", err)
	}
	a.UI.OK("nginx: worker_connections %d, gzip, buffers (%s)", p.NgxConn, conf)
	return nil
}

// All ports tune_all after sizing: print the report, then db, php, nginx. An
// error stops the remaining steps.
func (a Applier) All(ctx context.Context, in Inputs, p Plan) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("tune: %w", err)
	}
	p.Report(in, a.UI.Stdout())
	if err := a.DB(ctx, in, p); err != nil {
		return err
	}
	if err := a.PHP(ctx, in, p); err != nil {
		return err
	}
	return a.Nginx(ctx, in, p)
}
