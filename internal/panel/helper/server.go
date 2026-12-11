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

	"meow/internal/core/hostlock"
	"meow/internal/core/isolation"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/panel/helper/rpc"
)

func errf(code, msg string) *rpc.Error { return &rpc.Error{Code: code, Message: msg} }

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

	// OpenTarget and ProbeHostKey connect to remote backup targets; nil uses the
	// real network (tests inject fakes).
	OpenTarget   func(context.Context, rpc.TargetSpec) (Target, error)
	ProbeHostKey func(context.Context, rpc.TargetSpec) (string, error)
}

// ConfigFor derives the directory layout and allowlists from env.json.
// Callers fill AllowedUIDs, WebUID/WebGID and Runner.
func ConfigFor(e *state.Env) Config {
	return Config{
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
	actions     map[string]func(context.Context, json.RawMessage) (any, error)
	mu          sync.Mutex // actions run one at a time
	ioTimeout   time.Duration

	backupRunning atomic.Bool // a backup.run or backup.restore is in flight

	tools *jobRunner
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
	s.actions = map[string]func(context.Context, json.RawMessage) (any, error){
		rpc.ActionSvcControl:      s.svcControl,
		rpc.ActionSvcTest:         s.svcTest,
		rpc.ActionNginxTestReload: s.nginxTestReload,
		rpc.ActionFSWriteAtomic:   s.writeAtomic,

		rpc.ActionNginxWriteVhost:  s.writeVhost,
		rpc.ActionNginxDeleteVhost: s.deleteVhost,
		rpc.ActionNginxFileList:    s.nginxFileList,
		rpc.ActionNginxFileRead:    s.nginxFileRead,
		rpc.ActionNginxFileTest:    s.nginxFileTest,
		rpc.ActionNginxFileSave:    s.nginxFileSave,

		rpc.ActionNginxSnippetList:    s.nginxSnippetList,
		rpc.ActionNginxSnippetPreview: s.nginxSnippetPreview,
		rpc.ActionNginxSnippetApply:   s.nginxSnippetApply,
		rpc.ActionNginxSnippetRemove:  s.nginxSnippetRemove,
		rpc.ActionSiteCreate:          s.siteCreate,
		rpc.ActionSiteDatabase:        s.siteDatabase,
		rpc.ActionSiteIdentity:        s.siteIdentity,
		rpc.ActionSiteRemove:          s.siteRemove,
		rpc.ActionSiteServing:         s.applySiteServing,
		rpc.ActionSiteScan:            s.siteScan,
		rpc.ActionPHPWritePool:        s.writePool,
		rpc.ActionPHPDeletePool:       s.deletePool,
		rpc.ActionPHPWriteIni:         s.writeIni,
		rpc.ActionPHPExtList:          s.phpExtList,
		rpc.ActionPHPPackages:         s.phpPackages,
		rpc.ActionPackageStatus:       s.packageStatus,
		rpc.ActionPackageCheck:        s.packageCheck,
		rpc.ActionPHPExtAdd:           s.phpExtAdd,
		rpc.ActionPHPExtRemove:        s.phpExtRemove,
		rpc.ActionPHPLegacy:           s.phpLegacy,
		rpc.ActionPHPList:             s.phpList,
		rpc.ActionPHPInstall:          s.phpInstall,
		rpc.ActionPHPRemove:           s.phpRemove,
		rpc.ActionPHPDefault:          s.phpDefault,

		rpc.ActionDBCreate:          s.dbCreate,
		rpc.ActionDBDrop:            s.dbDrop,
		rpc.ActionDBUserCreate:      s.dbUserCreate,
		rpc.ActionDBUserSetPassword: s.dbUserSetPassword,
		rpc.ActionDBUserDrop:        s.dbUserDrop,
		rpc.ActionDBGrantSet:        s.dbGrantSet,
		rpc.ActionDBGrantRevoke:     s.dbGrantRevoke,
		rpc.ActionDBList:            s.dbList,
		rpc.ActionDBAdopt:           s.dbAdopt,

		rpc.ActionCertIssue:  s.certIssue,
		rpc.ActionCertRenew:  s.certRenew,
		rpc.ActionCertUpload: s.certUpload,
		rpc.ActionCertRemove: s.certRemove,
		rpc.ActionCertGet:    s.certGet,
		rpc.ActionCertList:   s.certList,

		rpc.ActionLogList: s.logList,
		rpc.ActionLogTail: s.logTail,

		rpc.ActionFSList:   s.fsList,
		rpc.ActionFSRead:   s.fsRead,
		rpc.ActionFSWrite:  s.fsWrite,
		rpc.ActionFSMkdir:  s.fsMkdir,
		rpc.ActionFSDelete: s.fsDelete,
		rpc.ActionFSRename: s.fsRename,
		rpc.ActionFSUpload: s.fsUpload,

		rpc.ActionCronWrite: s.cronWrite,

		rpc.ActionBackupRun:     s.backupRun,
		rpc.ActionBackupList:    s.backupList,
		rpc.ActionBackupDelete:  s.backupDelete,
		rpc.ActionBackupRestore: s.backupRestore,

		rpc.ActionBackupPush:         s.backupPush,
		rpc.ActionBackupPull:         s.backupPull,
		rpc.ActionBackupRemoteList:   s.backupRemoteList,
		rpc.ActionBackupRemoteDelete: s.backupRemoteDelete,
		rpc.ActionBackupTargetTest:   s.backupTargetTest,

		rpc.ActionSecurityFail2ban: s.fail2ban,
		rpc.ActionFail2banChange:   s.fail2banChange,
		rpc.ActionSecurityFirewall: s.firewall,

		rpc.ActionToolsRun:    s.toolsRun,
		rpc.ActionToolsStatus: s.toolsStatus,
		rpc.ActionToolsList:   s.toolsList,
	}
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

// Serve accepts connections until l is closed.
func (s *Server) Serve(l net.Listener) error {
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go s.serveConn(c)
	}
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
	var d rpc.DomainArgs
	json.Unmarshal(req.Args, &d)
	if !rpc.ValidDomain(d.Domain) {
		d.Domain = "-"
	}
	log.Printf("helper: uid=%d action=%q domain=%s result=%s", uid, req.Action, d.Domain, code)
	reply(resp)
}

// timeout bounds one request. certbot runs take longer than the default; they
// get ACMETimeout for the run plus the default for the rest.
func (s *Server) timeout(action string) time.Duration {
	if action == rpc.ActionPackageCheck {
		return 4 * time.Minute
	}
	if longRunning[action] {
		return s.cfg.BackupTimeout
	}
	if action == rpc.ActionCertIssue || action == rpc.ActionCertRenew {
		return s.cfg.ACMETimeout + s.cfg.Timeout
	}
	return s.cfg.Timeout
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
	if domainLocked[req.Action] {
		lockCtx, release, err := s.lockSite(ctx, req.Args)
		if err != nil {
			return rpc.Response{Error: err}
		}
		defer release()
		ctx = lockCtx
	}
	// Backups run for minutes and are single-flight (backupRunning); they
	// take s.mu only briefly where they touch shared state.
	if !longRunning[req.Action] && !networkOnly[req.Action] {
		s.mu.Lock()
		defer s.mu.Unlock()
		ctx = hostlock.MarkHelperMutex(ctx)
	}
	out, err := act(ctx, req.Args)
	if err != nil {
		var he *rpc.Error
		if !errors.As(err, &he) {
			he = errf(rpc.CodeInternal, err.Error())
		}
		return rpc.Response{Error: he}
	}
	data, err := json.Marshal(out)
	if err != nil {
		return rpc.Response{Error: errf(rpc.CodeInternal, err.Error())}
	}
	return rpc.Response{OK: true, Data: data}
}

// domainLocked actions change one site's serving or account state. Handle
// takes that site's lifecycle lock for them before s.mu, and the code they
// reach re-enters it through the ctx.
var domainLocked = map[string]bool{
	rpc.ActionNginxWriteVhost:    true,
	rpc.ActionNginxDeleteVhost:   true,
	rpc.ActionNginxSnippetApply:  true,
	rpc.ActionNginxSnippetRemove: true,
	rpc.ActionSiteServing:        true,
	rpc.ActionPHPWritePool:       true,
	rpc.ActionPHPDeletePool:      true,
	rpc.ActionCertIssue:          true,
	rpc.ActionCertRenew:          true,
	rpc.ActionCertUpload:         true,
	rpc.ActionCertRemove:         true,
	rpc.ActionCronWrite:          true,
	rpc.ActionSiteCreate:         true,
	rpc.ActionSiteRemove:         true,
	rpc.ActionSiteDatabase:       true,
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
	return s.lockDomain(ctx, d.Domain)
}

// lockDomain takes domain's lifecycle lock, waiting for siteWait: until 5s
// before the request's deadline, capped at the default request budget
// (cfg.Timeout) less 5s, so the busy error still reaches the panel.
func (s *Server) lockDomain(ctx context.Context, domain string) (context.Context, func(), *rpc.Error) {
	lockCtx, release, err := isolation.LockLifecycleWithin(ctx, s.cfg.Root, domain, s.siteWait(ctx))
	if err != nil {
		if busy, ok := errors.AsType[*hostlock.BusyError](err); ok {
			return nil, nil, errf(rpc.CodeBusy, fmt.Sprintf("site %s is being changed by %s", domain, busy.HeldBy()))
		}
		if ctx.Err() != nil {
			return nil, nil, errf(rpc.CodeTimeout, "site lock: "+ctx.Err().Error())
		}
		return nil, nil, errf(rpc.CodeInternal, err.Error())
	}
	return lockCtx, release, nil
}

// siteWait is how long a panel request waits for a site lock: until 5s
// before its deadline, but never past the default request budget less 5s.
// cert.issue and backup.restore get longer deadlines for their work, not for
// the wait; the panel calls them with a shorter timeout and must still get
// the busy error naming the holder.
func (s *Server) siteWait(ctx context.Context) time.Duration {
	budget := s.cfg.Timeout
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline))
	}
	return max(budget-5*time.Second, 0)
}

// requestOp names a request in the locks it holds: "panel: <action>", plus
// the domain when the args carry a valid one. Other args are never recorded.
func requestOp(req rpc.Request) string {
	op := "panel: " + req.Action
	var d rpc.DomainArgs
	if json.Unmarshal(req.Args, &d) == nil && rpc.ValidDomain(d.Domain) {
		op += " " + d.Domain
	}
	return op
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
