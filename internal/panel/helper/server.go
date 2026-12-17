package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"meow/internal/core/errs"
	"meow/internal/core/hostlock"
	"meow/internal/core/hostunit"
	"meow/internal/core/isolation"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	coreupdate "meow/internal/core/update"
	"meow/internal/panel/helper/rpc"
)

func errf(code, msg string) *rpc.Error { return &rpc.Error{Code: code, Message: msg} }

// mapCoreErr translates domain errors (*errs.Error and hostlock.ErrBusy) into
// helper RPC errors.
func mapCoreErr(err error) error {
	if err == nil {
		return nil
	}
	var de *errs.Error
	if errors.As(err, &de) {
		switch de.Kind {
		case errs.KindValidation:
			var field string
			if len(de.Fields) > 0 {
				field = de.Fields[0].Field
			}
			return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: field, Message: de.Error()}
		case errs.KindConflict:
			return errf(rpc.CodeConflict, de.Error())
		case errs.KindNotFound:
			return errf(rpc.CodeNotFound, de.Error())
		case errs.KindBusy:
			return errf(rpc.CodeBusy, de.Error())
		case errs.KindTimeout:
			return errf(rpc.CodeTimeout, de.Error())
		case errs.KindIO:
			return errf(rpc.CodeIO, de.Error())
		case errs.KindExecution:
			return errf(rpc.CodeExecFailed, de.Error())
		}
	}
	if errors.Is(err, hostlock.ErrBusy) {
		return errf(rpc.CodeBusy, err.Error())
	}
	return errf(rpc.CodeExecFailed, err.Error())
}

func coreErrResult[T any](result T, err error) (T, error) {
	if err == nil {
		return result, nil
	}
	return result, mapCoreErr(err)
}

var unitRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._-]{0,127}$`)

type Config struct {
	AllowedUIDs   []uint32      // peers allowed to connect
	Units         []string      // systemd units svc.control may touch
	Roots         []string      // directories fs.* actions are jailed to
	NginxDir      string        // vhost dir shared with the installer (<nginx_conf_dir>/conf.d)
	HtpasswdDir   string        // managed basic-auth files (<nginx_conf_dir>/lemp-htpasswd)
	CertDir       string        // per-domain dirs of uploaded certificates referenced by SSL vhosts
	LEDir         string        // certbot's config dir (live/<domain> = Let's Encrypt certs); "" disables cert.issue/cert.renew
	EnvFile       string        // env.json override; defaults to the store under Root
	StateFile     string        // the installer's state file (acme_email); optional
	ACMETimeout   time.Duration // bound on one certbot run; default 150s
	WebUser       string        // PHP-FPM pools run as this user
	WebUID        int           // owner of created doc root dirs
	WebGID        int           // group of doc root dirs and htpasswd files
	PHP           []state.PHP   // installed PHP versions and their dirs
	DB            state.DB      // database server; Engine "" disables db.* actions
	DBNetworkFile string        // the panel's network option file (db.NetworkFile); "" disables db.network_*
	CronDir       string        // per-site cron files lemp-<domain> (CronDir); "" disables cron.write
	LogDir        string        // per-site nginx logs <domain>.{access,error}.log live here
	Logs          []rpc.LogFile // fixed allowlisted logs (see LogsFor); log.* reads only these and LogDir's site logs
	BackupDir     string        // root-only dir for backup archives; "" disables backup.*
	BackupTimeout time.Duration // bound on one backup.run / restore / push / pull; default 2h
	CredsStore    *secrets.Store
	ToolTimeout   time.Duration // bound on one tools job; default 30m
	Root          string        // optional root prefix for core packages (tests)
	ToolRunner    func(ctx context.Context, a rpc.ToolRunArgs, out io.Writer) error
	OwnedFile     string     // DBs/accounts the helper created (see owned.go); required with a DB engine
	SELinux       bool       // rhel family: repair /run/nginx.pid's label after `nginx -t`
	Runner        sys.Runner // runs systemctl / nginx / php-fpm / core tools
	// LookupUser resolves a site user's ids; nil uses the system's accounts.
	LookupUser func(name string) (uid, gid int, err error)
	Accounts   isolation.Accounts // nil = isolation.Remote
	Timeout    time.Duration      // per-request action timeout; default 60s
	// LookupHost replaces the system resolver for the www alias checks (tests
	// inject fakes).
	LookupHost func(ctx context.Context, host string) ([]string, error)

	// OpenTarget and ProbeHostKey connect to remote backup targets; nil uses the
	// real network (tests inject fakes).
	OpenTarget   func(context.Context, rpc.TargetSpec) (Target, error)
	ProbeHostKey func(context.Context, rpc.TargetSpec) (string, error)
}

// ConfigFor derives the directory layout and allowlists from env.json.
// Callers fill AllowedUIDs, WebUID/WebGID and Runner.
func ConfigFor(e *state.Env) Config {
	c := Config{
		Units:       rpc.Units(e),
		Roots:       []string{isolation.Home("")},
		NginxDir:    filepath.Join(e.NginxConfDir, "conf.d"),
		HtpasswdDir: filepath.Join(e.NginxConfDir, "lemp-htpasswd"),
		CertDir:     filepath.Join(e.NginxConfDir, "lemp-certs"),
		LEDir:       LetsEncryptDir,
		StateFile:   StateFile,
		WebUser:     e.WebUser,
		PHP:         e.PHP,
		DB:          e.DB,
		OwnedFile:   db.OwnedFile,
		LogDir:      LogDir,
		CronDir:     CronDir,
		BackupDir:   BackupDir,
		Logs:        LogsFor(e),
		SELinux:     e.Family == "rhel",
	}
	if e.DB.Engine != "" {
		c.DBNetworkFile = db.NetworkFile(e.Family, e.DB.Engine)
	}
	return c
}

// Fixed by the helper, never taken from env or requests: where certbot and
// the installer keep their state.
const (
	LetsEncryptDir = "/etc/letsencrypt"
	StateFile      = "/etc/meow-lemp/state"
)

// safeRe: config values interpolated into templates (env.json is validated
// on load; this re-checks whatever Config the helper was given).
var safeRe = regexp.MustCompile(`^[A-Za-z0-9/._-]*$`)

type Server struct {
	cfg         Config
	units       map[string]bool
	staticUnits map[string]bool
	ledger      *db.Ledger
	actions     map[string]actionDecl // see actions_registry.go
	mu          sync.Mutex            // actions run one at a time
	ioTimeout   time.Duration

	backupRunning atomic.Bool // a backup.run or backup.restore is in flight

	tools *jobRunner

	// Shutdown bookkeeping. connMu guards only these fields and is never held
	// while a request runs, so it stays outside the lock order (ADR 0001).
	connMu    sync.Mutex
	closing   bool
	listeners []net.Listener
	conns     sync.WaitGroup // in-flight connections
}

func New(cfg Config) (*Server, error) {
	if cfg.Runner == nil {
		return nil, errors.New("helper: no runner")
	}
	if cfg.LookupUser == nil {
		cfg.LookupUser = lookupUser
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 60 * time.Second
	}
	if cfg.ACMETimeout <= 0 {
		cfg.ACMETimeout = 150 * time.Second
	}
	if cfg.BackupTimeout <= 0 {
		cfg.BackupTimeout = 2 * time.Hour
	}
	if cfg.ToolTimeout <= 0 {
		cfg.ToolTimeout = 30 * time.Minute
	}
	s := &Server{cfg: cfg, units: map[string]bool{}, staticUnits: map[string]bool{}, ioTimeout: 5 * time.Second, tools: newJobRunner()}
	for _, u := range cfg.Units {
		if !unitRe.MatchString(u) {
			return nil, fmt.Errorf("helper: invalid unit name %q", u)
		}
		s.units[u] = true
		s.staticUnits[u] = true
	}
	managed := []string{cfg.NginxDir, cfg.HtpasswdDir, cfg.CertDir, cfg.OwnedFile, cfg.LEDir, cfg.CronDir, cfg.BackupDir}
	cfg.PHP = slices.Clone(cfg.PHP)
	s.cfg.PHP = cfg.PHP
	for _, p := range cfg.PHP {
		if p.FPMService != "nginx" && p.FPMService != cfg.DB.Service {
			delete(s.staticUnits, p.FPMService)
		}
		managed = append(managed, p.PoolDir, p.IniDir)
	}
	ids := map[string]bool{}
	for _, l := range cfg.Logs {
		if !rpc.LogIDRe.MatchString(l.ID) || ids[l.ID] || !cleanAbs(l.Path) {
			return nil, fmt.Errorf("helper: invalid or duplicate log %+v", l)
		}
		ids[l.ID] = true
	}
	if cfg.LogDir != "" && !cleanAbs(cfg.LogDir) {
		return nil, fmt.Errorf("helper: invalid LogDir %q", cfg.LogDir)
	}
	for _, d := range managed {
		if d != "" && (!filepath.IsAbs(d) || filepath.Clean(d) != d || d == "/") {
			return nil, fmt.Errorf("helper: managed dir must be a clean absolute path other than /: %q", d)
		}
	}
	for _, v := range []string{cfg.WebUser, cfg.CertDir, cfg.HtpasswdDir} {
		if !safeRe.MatchString(v) {
			return nil, fmt.Errorf("helper: unsafe config value %q", v)
		}
	}
	for _, p := range cfg.PHP {
		if !safeRe.MatchString(p.Ver + p.SockDir) {
			return nil, fmt.Errorf("helper: unsafe php config %+v", p)
		}
		if err := checkPHPSocket(p); err != nil {
			return nil, err
		}
	}
	if cfg.DBNetworkFile != "" && !cleanAbs(cfg.DBNetworkFile) {
		return nil, fmt.Errorf("helper: invalid db network file %q", cfg.DBNetworkFile)
	}
	if err := checkDBConfig(cfg.DB); err != nil {
		return nil, err
	}
	if cfg.DB.Engine != "" {
		if !cleanAbs(cfg.OwnedFile) {
			return nil, fmt.Errorf("helper: a DB engine needs a clean absolute OwnedFile, got %q", cfg.OwnedFile)
		}
		var err error
		if s.ledger, err = db.NewLedger(cfg.OwnedFile); err != nil {
			return nil, err
		}
	}
	for _, r := range cfg.Roots {
		if !filepath.IsAbs(r) || filepath.Clean(r) != r || r == "/" {
			return nil, fmt.Errorf("helper: root must be a clean absolute path other than /: %q", r)
		}
		for _, d := range managed {
			if d != "" && (within(r, d) || within(d, r)) {
				return nil, fmt.Errorf("helper: root %q overlaps managed dir %q", r, d)
			}
		}
	}
	s.actions = s.declare()
	return s, nil
}

// within reports whether path p is dir or inside it (lexically).
func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+"/")
}

// EnsureDir creates dir with mode 0755 owned by uid:gid if missing. An
// existing entry must be a real directory (not a symlink).
func EnsureDir(dir string, uid, gid int) error {
	err := os.Mkdir(dir, 0o755)
	if errors.Is(err, fs.ErrExist) {
		fi, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return fmt.Errorf("helper: %s exists and is not a directory", dir)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o755); err != nil { // undo umask
		return err
	}
	return os.Chown(dir, uid, gid)
}

// Listen creates the unix socket at path with mode 0660 and, if gid >= 0,
// group gid. A stale socket at path is removed; any other file is refused.
func Listen(path string, gid int) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&fs.ModeSocket == 0 {
			return nil, fmt.Errorf("helper: %s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// Until the chmod the socket has umask permissions; the peer uid check
	// still guards every connection.
	if err := os.Chmod(path, 0o660); err != nil {
		l.Close()
		return nil, err
	}
	if gid >= 0 {
		if err := os.Chown(path, -1, gid); err != nil {
			l.Close()
			return nil, err
		}
	}
	return l, nil
}

// ErrServerClosed is returned by Serve after Shutdown.
var ErrServerClosed = errors.New("helper: server closed")

// Serve accepts connections until l is closed or Shutdown is called.
func (s *Server) Serve(l net.Listener) error {
	s.connMu.Lock()
	if s.closing {
		s.connMu.Unlock()
		l.Close()
		return ErrServerClosed
	}
	s.listeners = append(s.listeners, l)
	s.connMu.Unlock()
	for {
		c, err := l.Accept()
		if err != nil {
			s.connMu.Lock()
			closing := s.closing
			s.connMu.Unlock()
			if closing {
				return ErrServerClosed
			}
			return err
		}
		s.connMu.Lock()
		if s.closing {
			s.connMu.Unlock()
			c.Close()
			return ErrServerClosed
		}
		s.conns.Add(1)
		s.connMu.Unlock()
		go func() {
			defer s.conns.Done()
			s.serveConn(c)
		}()
	}
}

// Shutdown stops a helper gracefully: it closes the listeners (which removes
// the socket), cancels a running tools job, and waits for in-flight requests
// and that job to finish. It returns ctx.Err() when requests are still running
// as ctx ends; the job's wait is bounded on its own by jobRunner.Close.
// Requests are not cancelled: they finish or the process exit ends them, and
// the kernel then drops their flock locks.
func (s *Server) Shutdown(ctx context.Context) error {
	s.connMu.Lock()
	s.closing = true
	ls := s.listeners
	s.listeners = nil
	s.connMu.Unlock()
	for _, l := range ls {
		l.Close()
	}

	jobDone := make(chan bool, 1)
	go func() { jobDone <- s.tools.Close() }()
	connsDone := make(chan struct{})
	go func() {
		s.conns.Wait()
		close(connsDone)
	}()

	var err error
	select {
	case <-connsDone:
	case <-ctx.Done():
		err = ctx.Err()
	}
	select {
	case ok := <-jobDone:
		if !ok {
			log.Printf("helper: the running tools job did not stop in time; abandoning it")
		}
	case <-ctx.Done():
		if err == nil {
			err = ctx.Err()
		}
	}
	return err
}

func (s *Server) serveConn(c net.Conn) {
	defer c.Close()
	reply := func(r rpc.Response) {
		c.SetWriteDeadline(time.Now().Add(s.ioTimeout))
		json.NewEncoder(c).Encode(r)
	}

	uid, err := peerUID(c)
	if err != nil || !slices.Contains(s.cfg.AllowedUIDs, uid) {
		log.Printf("helper: rejected peer uid=%d err=%v", uid, err)
		reply(rpc.Response{Error: errf(rpc.CodeForbidden, "peer not allowed")})
		return
	}

	c.SetReadDeadline(time.Now().Add(s.ioTimeout))
	var req rpc.Request
	dec := json.NewDecoder(io.LimitReader(c, rpc.MaxRequestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		reply(rpc.Response{Error: errf(rpc.CodeBadRequest, "malformed, oversized or incomplete request")})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), s.timeout(req.Action))
	defer cancel()
	resp := s.Handle(ctx, req)
	code := "ok"
	if resp.Error != nil {
		code = resp.Error.Code
	}
	// Only action, result and the (validated) domain are logged: never
	// args, which may carry passwords or private keys.
	domain, ok := requestDomain(req.Args)
	if !ok {
		domain = "-"
	}
	log.Printf("helper: uid=%d action=%q domain=%s result=%s", uid, req.Action, domain, code)
	reply(resp)
}

// Handle runs one request. Exposed for tests; the socket path is Serve.
func (s *Server) Handle(ctx context.Context, req rpc.Request) rpc.Response {
	act, ok := s.actions[req.Action]
	if !ok {
		return rpc.Response{Error: errf(rpc.CodeUnknownAction, fmt.Sprintf("unknown action %q", req.Action))}
	}
	ctx = hostlock.WithOp(ctx, requestOp(req))
	// The site lock comes before s.mu in the lock order, so a request waiting
	// for a busy site does not stall panel actions on other sites.
	if act.site == takesSiteLock {
		lockCtx, release, err := s.lockSite(ctx, req.Args)
		if err != nil {
			return rpc.Response{Error: err}
		}
		defer release()
		ctx = lockCtx
	}
	// Long-running and network-only actions skip s.mu (see mutexPolicy).
	if act.mutex == holdsMutex {
		s.mu.Lock()
		defer s.mu.Unlock()
		ctx = hostlock.MarkHelperMutex(ctx)
	}
	out, err := act.run(ctx, req.Args)
	if err != nil {
		var he *rpc.Error
		if !errors.As(err, &he) {
			he = errf(rpc.CodeInternal, err.Error())
		}
		if (he.Code == rpc.CodeExecFailed || he.Code == rpc.CodeIO) && act.compactDiag {
			log.Printf("helper: action=%q detail=%q", req.Action, hostunit.CompactDiagnostic(he.Message))
		}
		return rpc.Response{Error: he}
	}
	data, err := json.Marshal(out)
	if err != nil {
		return rpc.Response{Error: errf(rpc.CodeInternal, err.Error())}
	}
	return rpc.Response{OK: true, Data: data}
}

// lockSite takes the lifecycle lock of the domain in a request's args.
func (s *Server) lockSite(ctx context.Context, raw json.RawMessage) (context.Context, func(), *rpc.Error) {
	var d rpc.DomainArgs
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, nil, errf(rpc.CodeInvalidArgs, err.Error())
		}
	}
	if !rpc.ValidDomain(d.Domain) {
		return nil, nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "domain", Message: "invalid domain"}
	}
	return s.lock(ctx, siteLock, d.Domain)
}

// requestOp names a request in the locks it holds: "panel: <action>", plus
// the domain when the args carry a valid one. Other args are never recorded.
func requestOp(req rpc.Request) string {
	op := "panel: " + req.Action
	if domain, ok := requestDomain(req.Args); ok {
		op += " " + domain
	}
	return op
}

// requestDomain returns the valid domain in a request's args, if any. Callers
// use it for logging and lock naming; it never fails a request.
func requestDomain(raw json.RawMessage) (string, bool) {
	var d rpc.DomainArgs
	if json.Unmarshal(raw, &d) != nil || !rpc.ValidDomain(d.Domain) {
		return "", false
	}
	return d.Domain, true
}

// decodeArgs strictly decodes exactly one JSON object into T.
func decodeArgs[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return v, errf(rpc.CodeInvalidArgs, err.Error())
	}
	if dec.More() {
		return v, errf(rpc.CodeInvalidArgs, "trailing data after args")
	}
	return v, nil
}

// systemSelfUpdate launches `meow update` in a detached transient systemd
// unit so binary replacement and the subsequent restart of meow-helper and
// meow-panel run outside the helper's sandbox and survive helper shutdown.
func (s *Server) systemSelfUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.SelfUpdateArgs](raw)
	if err != nil {
		return nil, err
	}
	runner := hostunit.Runner{Sys: s.cfg.Runner, Env: helperEnv}
	launch, err := coreupdate.StartPanelUpdate(ctx, s.cfg.Root, runner, coreupdate.ReleaseApproval(args))
	if err != nil {
		return nil, mapCoreErr(err)
	}
	return rpc.SelfUpdateResult{Unit: launch.Unit, ID: launch.ID}, nil
}

func (s *Server) systemSelfUpdateStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.SelfUpdateStatusArgs](raw)
	if err != nil {
		return nil, err
	}
	runner := hostunit.Runner{Sys: s.cfg.Runner, Env: helperEnv}
	attempt, err := coreupdate.PanelUpdateStatus(ctx, s.cfg.Root, runner, args.ID)
	if err != nil {
		return nil, mapCoreErr(err)
	}
	return rpc.SelfUpdateStatus{Version: attempt.Version, State: attempt.State}, nil
}
