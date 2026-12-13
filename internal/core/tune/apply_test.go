package tune

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/php"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
)

type stubDistro struct {
	inc *[]string // DBConfInclude arguments
}

func (stubDistro) DBConfFile(e string) string {
	if e == "mariadb" {
		return "/etc/mysql/mariadb.conf.d/99-lemp.cnf"
	}
	return "/etc/mysql/mysql.conf.d/zz-lemp.cnf"
}
func (s stubDistro) DBConfInclude(_ context.Context, cnf string) error {
	if s.inc != nil {
		*s.inc = append(*s.inc, cnf)
	}
	return nil
}
func (stubDistro) PHPFPMService(v string) string        { return "php" + v + "-fpm" }
func (stubDistro) PHPFPMBin(v string) string            { return "/usr/sbin/php-fpm" + v }
func (stubDistro) PHPPoolFile(v string) string          { return "/etc/php/" + v + "/fpm/pool.d/www.conf" }
func (stubDistro) PHPIniDir(v string) string            { return "/etc/php/" + v + "/fpm/conf.d" }
func (stubDistro) NginxFixLabels(context.Context) error { return nil }

type env struct {
	f    *sys.Fake
	out  *bytes.Buffer
	root string
	a    Applier
}

func newEnv(t *testing.T, engine string, dry bool) *env {
	t.Helper()
	f := sys.NewFake()
	out := &bytes.Buffer{}
	u := ui.New(ui.Options{Out: out, Err: &bytes.Buffer{}, DebugDir: "/nonexistent-meow-test", Runner: f, DryRun: dry})
	root := t.TempDir()
	d := stubDistro{}
	s := svc.Manager{UI: u, Runner: f}
	e := &env{f: f, out: out, root: root}
	e.a = Applier{
		D: d, PHPVersions: []string{"8.3"}, Ini: php.Ini{D: d, Root: root},
		Layout: nginx.At(root),
		Txn:    txn.New(f, u, d, s), UI: u, Runner: f, Root: root, Storage: "ssd",
	}
	if engine != "" {
		e.a.Server = &db.Server{Engine: engine, Service: engine, Runner: f, UI: u}
	}
	return e
}

func (e *env) path(p string) string { return filepath.Join(e.root, p) }

func (e *env) write(t *testing.T, p, s string) {
	t.Helper()
	full := e.path(p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (e *env) read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(e.path(p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (e *env) exists(p string) bool { _, err := os.Stat(e.path(p)); return err == nil }

func eq(t *testing.T, name string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %#v\nwant %#v", name, got, want)
	}
}

var (
	in   = Inputs{RAMMB: 4096, CPUs: 2, Role: "shared", Engine: "mariadb", HaveDB: true, HavePHP: true}
	plan = Plan{DBPool: 2000, DBLog: 500, DBConn: 100, DBTmp: 64, DBTables: 2000, DBThreadCache: 8,
		FPMMax: 20, FPMStart: 8, FPMMinSP: 2, FPMMaxSP: 12, OPC: 192, NgxConn: 2048, PMDefault: "dynamic"}
)

const (
	mariaCnf   = "etc/mysql/mariadb.conf.d/99-lemp.cnf"
	mysqlCnf   = "etc/mysql/mysql.conf.d/zz-lemp.cnf"
	poolFile   = "etc/php/8.3/fpm/pool.d/www.conf"
	tuningIni  = "etc/php/8.3/fpm/conf.d/98-lemp-tuning.ini"
	ngxTune    = "etc/nginx/conf.d/00-lemp.conf"
	ngxMain    = "etc/nginx/nginx.conf"
	scalarLine = "mariadb -N -e SELECT @@innodb_buffer_pool_size/1048576"
)

func dbCnf(redo, ioc, iocm, thr string) string {
	return "# managed by lemp: sized for 4096 MB RAM, 2 CPU, role shared. 'meow tune' rewrites this file.\n" +
		"[mysqld]\ncharacter-set-server = utf8mb4\ncollation-server = utf8mb4_unicode_ci\n\n" +
		"innodb_buffer_pool_size = 2000M\n" + redo + "\n" +
		"innodb_io_capacity = " + ioc + "\ninnodb_io_capacity_max = " + iocm + "\n" +
		"innodb_read_io_threads = " + thr + "\ninnodb_write_io_threads = " + thr + "\n\n" +
		"max_connections = 100\nthread_cache_size = 8\ntable_open_cache = 2000\n" +
		"tmp_table_size = 64M\nmax_heap_table_size = 64M\nmax_allowed_packet = 128M\n\n" +
		"slow_query_log = 1\nlong_query_time = 2\n"
}

func TestDBBytesMariaDBSSD(t *testing.T) {
	e := newEnv(t, "mariadb", false)
	e.f.On(scalarLine, sys.Result{Stdout: []byte("1900\n")}, nil)
	if err := e.a.DB(context.Background(), in, plan); err != nil {
		t.Fatal(err)
	}
	eq(t, "cnf", e.read(t, mariaCnf), dbCnf("innodb_log_file_size = 500M", "2000", "4000", "4"))
	st, _ := os.Stat(e.path(mariaCnf))
	eq(t, "mode", st.Mode().Perm(), os.FileMode(0o644))
	eq(t, "lines", e.f.Lines(), []string{"systemctl restart mariadb", scalarLine})
}

func TestDBBytesMySQLHDD(t *testing.T) {
	e := newEnv(t, "mysql", false)
	e.a.Storage = "hdd"
	i := in
	i.Engine = "mysql"
	i.CPUs = 16 // threads clamp to 8
	e.f.On("mysql -N -e SELECT @@innodb_buffer_pool_size/1048576", sys.Result{Stdout: []byte("2048.0000\n")}, nil)
	if err := e.a.DB(context.Background(), i, plan); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(dbCnf("innodb_redo_log_capacity = 500M", "200", "400", "8"), "2 CPU", "16 CPU", 1)
	eq(t, "cnf", e.read(t, mysqlCnf), want)
}

func TestDBVerificationBounds(t *testing.T) {
	for _, c := range []struct {
		got string
		ok  bool
	}{{"1800", true}, {"1799", false}, {"2200", true}, {"2201", false}, {"1900.5000", true}, {"", false}, {"abc", false}} {
		e := newEnv(t, "mariadb", false)
		e.f.On(scalarLine, sys.Result{Stdout: []byte(c.got + "\n")}, nil)
		err := e.a.DB(context.Background(), in, plan)
		if (err == nil) != c.ok {
			t.Errorf("got %q: err=%v want ok=%v", c.got, err, c.ok)
		}
	}
}

func TestDBRollbackRestoresPreviousFile(t *testing.T) {
	e := newEnv(t, "mariadb", false)
	e.write(t, mariaCnf, "old\n")
	e.f.On(scalarLine, sys.Result{Stdout: []byte("100\n")}, nil)
	err := e.a.DB(context.Background(), in, plan)
	if err == nil || !strings.Contains(err.Error(), "Database tuning failed and was rolled back") {
		t.Fatalf("err = %v", err)
	}
	eq(t, "restored", e.read(t, mariaCnf), "old\n")
	eq(t, "lines", e.f.Lines(), []string{"systemctl restart mariadb", scalarLine,
		"journalctl -u mariadb -n 20 --no-pager", "systemctl restart mariadb"})
}

func TestDBRollbackRemovesNewFile(t *testing.T) {
	e := newEnv(t, "mariadb", false)
	e.f.On("systemctl restart mariadb", sys.Result{}, errors.New("boom"))
	if err := e.a.DB(context.Background(), in, plan); err == nil {
		t.Fatal("want error")
	}
	if e.exists(mariaCnf) {
		t.Error("config should be removed")
	}
	// a failed restart is not followed by a query
	eq(t, "lines", e.f.Lines(), []string{"systemctl restart mariadb",
		"journalctl -u mariadb -n 20 --no-pager", "systemctl restart mariadb"})
}

const samplePool = "[www]\nuser = www-data\npm = dynamic\npm.max_children = 5\n;pm.start_servers = 2\n"

const wantPool = "[www]\nuser = www-data\npm = dynamic\npm.max_children = 20\npm.start_servers = 8\n" +
	"pm.min_spare_servers = 2\npm.max_spare_servers = 12\npm.process_idle_timeout = 10s\n" +
	"pm.max_requests = 500\ncatch_workers_output = yes\n"

const wantIni = "; managed by lemp: performance and hardening (99-lemp.ini loads after this and wins)\n" +
	"opcache.enable=1\nopcache.memory_consumption=192\nopcache.interned_strings_buffer=16\n" +
	"opcache.max_accelerated_files=20000\nopcache.validate_timestamps=1\nopcache.revalidate_freq=2\n" +
	"realpath_cache_size=4096k\nrealpath_cache_ttl=600\nexpose_php=Off\ndisplay_errors=Off\nlog_errors=On\n" +
	"zend.exception_ignore_args=On\nsession.use_strict_mode=1\nsession.use_only_cookies=1\nsession.cookie_httponly=1\n"

func TestPHPEditsAndIdempotent(t *testing.T) {
	e := newEnv(t, "", false)
	e.write(t, poolFile, samplePool)
	for i := 0; i < 2; i++ {
		if err := e.a.PHP(context.Background(), in, plan); err != nil {
			t.Fatal(err)
		}
		eq(t, "pool", e.read(t, poolFile), wantPool)
		eq(t, "ini", e.read(t, tuningIni), wantIni)
	}
	eq(t, "lines", e.f.Lines(), []string{"/usr/sbin/php-fpm8.3 -t", "systemctl restart php8.3-fpm",
		"/usr/sbin/php-fpm8.3 -t", "systemctl restart php8.3-fpm"})
}

func TestPHPOnDemandSkipsSpareKeys(t *testing.T) {
	e := newEnv(t, "", false)
	e.write(t, poolFile, samplePool)
	i := in
	i.PM = "ondemand"
	if err := e.a.PHP(context.Background(), i, plan); err != nil {
		t.Fatal(err)
	}
	want := "[www]\nuser = www-data\npm = ondemand\npm.max_children = 20\n;pm.start_servers = 2\n" +
		"pm.process_idle_timeout = 10s\npm.max_requests = 500\ncatch_workers_output = yes\n"
	eq(t, "pool", e.read(t, poolFile), want)
}

func TestPHPMissingPool(t *testing.T) {
	e := newEnv(t, "", false)
	err := e.a.PHP(context.Background(), in, plan)
	if err == nil || !strings.Contains(err.Error(), "is PHP 8.3 installed?") {
		t.Fatalf("err = %v", err)
	}
	eq(t, "lines", e.f.Lines(), []string{})
}

func TestPHPRejectedRollsBack(t *testing.T) {
	e := newEnv(t, "", false)
	e.write(t, poolFile, samplePool)
	e.f.On("/usr/sbin/php-fpm8.3 -t", sys.Result{}, errors.New("bad"))
	err := e.a.PHP(context.Background(), in, plan)
	if err == nil || !strings.Contains(err.Error(), "PHP-FPM 8.3 rejected") {
		t.Fatalf("err = %v", err)
	}
	eq(t, "pool", e.read(t, poolFile), samplePool)
	if e.exists(tuningIni) {
		t.Error("ini should be removed")
	}
	eq(t, "lines", e.f.Lines(), []string{"/usr/sbin/php-fpm8.3 -t"})
}

const mainConf = "user nginx;\nworker_processes auto;\nevents {\n    worker_connections  1024;\n}\n"

const wantTune = "# managed by lemp: http-level tuning (nginx.org's nginx.conf includes conf.d/*.conf)\n" +
	"server_tokens off;\nfastcgi_hide_header X-Powered-By;\n\n" +
	"tcp_nopush on;\ntcp_nodelay on;\nreset_timedout_connection on;\nclient_header_timeout 15s;\n" +
	"client_body_timeout 60s;\nsend_timeout 60s;\nclient_body_buffer_size 128k;\nlarge_client_header_buffers 4 16k;\n\n" +
	"# larger FastCGI buffers: big cookies and headers (Laravel, WordPress)\n" +
	"fastcgi_buffer_size 32k;\nfastcgi_buffers 16 16k;\n\n" +
	"open_file_cache max=2000 inactive=60s;\nopen_file_cache_valid 60s;\nopen_file_cache_min_uses 2;\nopen_file_cache_errors on;\n\n" +
	"gzip on;\ngzip_vary on;\ngzip_proxied any;\ngzip_comp_level 5;\ngzip_min_length 1024;\n" +
	"gzip_types text/plain text/css text/xml text/javascript application/javascript application/json\n" +
	"    application/xml application/rss+xml application/atom+xml application/wasm image/svg+xml\n" +
	"    font/ttf font/otf application/vnd.ms-fontobject;\n\n" +
	"log_format meow_json escape=json '{'\n" +
	"    '\"time\":\"$time_iso8601\",'\n" +
	"    '\"host\":\"$host\",'\n" +
	"    '\"remote_addr\":\"$remote_addr\",'\n" +
	"    '\"x_forwarded_for\":\"$http_x_forwarded_for\",'\n" +
	"    '\"method\":\"$request_method\",'\n" +
	"    '\"uri\":\"$request_uri\",'\n" +
	"    '\"status\":$status,'\n" +
	"    '\"bytes\":$body_bytes_sent,'\n" +
	"    '\"request_time\":$request_time,'\n" +
	"    '\"upstream_time\":\"$upstream_response_time\",'\n" +
	"    '\"upstream_addr\":\"$upstream_addr\",'\n" +
	"    '\"referer\":\"$http_referer\",'\n" +
	"    '\"user_agent\":\"$http_user_agent\",'\n" +
	"    '\"request_id\":\"$request_id\",'\n" +
	"    '\"scheme\":\"$scheme\",'\n" +
	"    '\"protocol\":\"$server_protocol\"'\n" +
	"'}';\n"

func TestNginxBytes(t *testing.T) {
	e := newEnv(t, "", false)
	e.write(t, ngxMain, mainConf)
	for i := 0; i < 2; i++ { // idempotent
		if err := e.a.Nginx(context.Background(), in, plan); err != nil {
			t.Fatal(err)
		}
		eq(t, "tune", e.read(t, ngxTune), wantTune)
		eq(t, "main", e.read(t, ngxMain),
			"user nginx;\nworker_processes auto;\nworker_rlimit_nofile 4096;\nevents {\n    worker_connections  2048;\n}\n")
	}
	eq(t, "lines", e.f.Lines(), []string{"nginx -t", "systemctl reload nginx", "nginx -t", "systemctl reload nginx"})
}

func TestNginxKeepsExistingRlimit(t *testing.T) {
	e := newEnv(t, "", false)
	e.write(t, ngxMain, "worker_processes 2;\nworker_rlimit_nofile 99;\n  worker_connections 5;\n")
	if err := e.a.Nginx(context.Background(), in, plan); err != nil {
		t.Fatal(err)
	}
	eq(t, "main", e.read(t, ngxMain), "worker_processes 2;\nworker_rlimit_nofile 99;\n  worker_connections 2048;\n")
}

func TestNginxRejectedRollsBack(t *testing.T) {
	e := newEnv(t, "", false)
	e.write(t, ngxMain, mainConf)
	e.write(t, ngxTune, "prev\n")
	e.f.On("nginx -t", sys.Result{}, errors.New("bad"))
	err := e.a.Nginx(context.Background(), in, plan)
	if err == nil || !strings.Contains(err.Error(), "nginx rejected") {
		t.Fatalf("err = %v", err)
	}
	eq(t, "tune", e.read(t, ngxTune), "prev\n")
	eq(t, "main", e.read(t, ngxMain), mainConf)
	eq(t, "lines", e.f.Lines(), []string{"nginx -t"})
}

func seed(t *testing.T, e *env) {
	e.write(t, poolFile, samplePool)
	e.write(t, ngxMain, mainConf)
}

func TestAllOrderAndReport(t *testing.T) {
	e := newEnv(t, "mariadb", false)
	seed(t, e)
	e.f.On(scalarLine, sys.Result{Stdout: []byte("2000\n")}, nil)
	if err := e.a.All(context.Background(), in, plan); err != nil {
		t.Fatal(err)
	}
	eq(t, "lines", e.f.Lines(), []string{
		"systemctl restart mariadb", scalarLine,
		"/usr/sbin/php-fpm8.3 -t", "systemctl restart php8.3-fpm",
		"nginx -t", "systemctl reload nginx"})
	var rep bytes.Buffer
	plan.Report(in, &rep)
	if !strings.HasPrefix(e.out.String(), rep.String()) {
		t.Errorf("report not printed first:\n%s", e.out.String())
	}
}

func TestAllDBErrorStopsBeforePHPAndNginx(t *testing.T) {
	e := newEnv(t, "mariadb", false)
	seed(t, e)
	e.f.On(scalarLine, sys.Result{Stdout: []byte("1\n")}, nil)
	if err := e.a.All(context.Background(), in, plan); err == nil {
		t.Fatal("want error")
	}
	for _, l := range e.f.Lines() {
		if strings.Contains(l, "php") || strings.Contains(l, "nginx") {
			t.Errorf("unexpected %q", l)
		}
	}
	eq(t, "pool untouched", e.read(t, poolFile), samplePool)
	if e.exists(ngxTune) {
		t.Error("nginx conf written")
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	e := newEnv(t, "mariadb", true)
	seed(t, e)
	if err := e.a.All(context.Background(), in, plan); err != nil {
		t.Fatal(err)
	}
	eq(t, "lines", e.f.Lines(), []string{})
	if e.exists(mariaCnf) || e.exists(tuningIni) || e.exists(ngxTune) {
		t.Error("files written in dry-run")
	}
	eq(t, "pool", e.read(t, poolFile), samplePool)
	eq(t, "main", e.read(t, ngxMain), mainConf)
	for _, w := range []string{"[dry-run] would restart mariadb", "[dry-run] would restart php8.3-fpm", "[dry-run] would reload nginx"} {
		if !strings.Contains(e.out.String(), w) {
			t.Errorf("missing %q in\n%s", w, e.out.String())
		}
	}
}

func TestContextCancelled(t *testing.T) {
	e := newEnv(t, "mariadb", false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.a.All(ctx, in, plan); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestDBConfIncludeGetsUnprefixedPath(t *testing.T) {
	e := newEnv(t, "mariadb", false)
	var got []string
	e.a.D = stubDistro{inc: &got}
	e.f.On(scalarLine, sys.Result{Stdout: []byte("2000\n")}, nil)
	if err := e.a.DB(context.Background(), in, plan); err != nil {
		t.Fatal(err)
	}
	eq(t, "include arg", got, []string{"/etc/mysql/mariadb.conf.d/99-lemp.cnf"})
}

func TestPHPDryRunMissingPoolSucceeds(t *testing.T) {
	e := newEnv(t, "", true)
	if err := e.a.PHP(context.Background(), in, plan); err != nil {
		t.Fatal(err)
	}
	eq(t, "pool not created", e.exists(poolFile), false)
	if !strings.Contains(e.out.String(), "[dry-run] would restart php8.3-fpm") {
		t.Errorf("output: %s", e.out.String())
	}
}

// hookRunner runs see before each command it passes on.
type hookRunner struct {
	sys.Runner
	see func(context.Context, sys.Cmd)
}

func (h hookRunner) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	h.see(ctx, c)
	return h.Runner.Run(ctx, c)
}

// Behaviour change: the restart with the restored file used to run after
// the config lock was released, without a bound, and its failure was
// dropped. It now runs under the lock, within db.RollbackRestartTimeout,
// and a failure is reported.
func TestDBRollbackRestartIsLockedBoundedAndReported(t *testing.T) {
	e := newEnv(t, "mariadb", false)
	e.a.Txn.WithLock(e.root)
	e.write(t, mariaCnf, "old\n")
	e.f.On(scalarLine, sys.Result{Stdout: []byte("100\n")}, nil)
	type seen struct {
		locked   bool
		deadline time.Time
	}
	var restarts []seen
	r := hookRunner{Runner: e.f, see: func(ctx context.Context, c sys.Cmd) {
		if c.Name != "systemctl" {
			return
		}
		_, release, err := hostlock.Acquire(context.Background(), hostlock.Config(e.root), hostlock.Options{})
		if err == nil {
			release()
		}
		d, _ := ctx.Deadline()
		restarts = append(restarts, seen{locked: errors.Is(err, hostlock.ErrBusy), deadline: d})
		if len(restarts) == 2 {
			e.f.On("systemctl restart mariadb", sys.Result{}, errors.New("exit status 1"))
		}
	}}
	e.a.Runner, e.a.Server.Runner = r, r
	err := e.a.DB(context.Background(), in, plan)
	if err == nil || !strings.Contains(err.Error(), "Database tuning failed and was rolled back") ||
		!strings.Contains(err.Error(), "rollback: restart: exit status 1") {
		t.Fatalf("err = %v", err)
	}
	eq(t, "restored", e.read(t, mariaCnf), "old\n")
	if len(restarts) != 2 {
		t.Fatalf("restarts = %+v, want 2", restarts)
	}
	for i, s := range restarts {
		if !s.locked {
			t.Errorf("restart %d ran without the config lock", i+1)
		}
	}
	if d := restarts[1].deadline; d.IsZero() || time.Until(d) > db.RollbackRestartTimeout {
		t.Errorf("rollback restart is unbounded (deadline %v)", d)
	}
}
