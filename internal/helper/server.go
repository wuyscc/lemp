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

	"meow/internal/core/stack/db"
	"meow/internal/core/state"
)

var unitRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._-]{0,127}$`)

type Config struct {
	AllowedUIDs   []uint32      // peers allowed to connect
	Units         []string      // systemd units svc.control may touch
	Roots         []string      // directories fs.* actions are jailed to
	NginxDir      string        // vhost dir shared with the installer (<nginx_conf_dir>/conf.d)
	HtpasswdDir   string        // managed basic-auth files (<nginx_conf_dir>/lemp-htpasswd)
	CertDir       string        // per-domain dirs of uploaded certificates referenced by SSL vhosts
	LEDir         string        // certbot's config dir (live/<domain> = Let's Encrypt certs); "" disables cert.issue/cert.renew
	StateFile     string        // the installer's state file (acme_email); optional
	ACMETimeout   time.Duration // bound on one certbot run; default 150s
	SitesRoot     string        // doc roots live in <SitesRoot>/<domain>
	SessionDir    string        // per-site PHP session dirs <SessionDir>/<domain>
	WebUser       string        // PHP-FPM pools run as this user
	WebUID        int           // owner of created doc root dirs
	WebGID        int           // group of doc root dirs and htpasswd files
	PHP           []state.PHP   // installed PHP versions and their dirs
	DB            state.DB      // database server; Engine "" disables db.* actions
	CronDir       string        // per-site cron files lemp-<domain> (CronDir); "" disables cron.write
	LogDir        string        // per-site nginx logs <domain>.{access,error}.log live here
	Logs          []LogFile     // fixed allowlisted logs (see LogsFor); log.* reads only these and LogDir's site logs
	BackupDir     string        // root-only dir for backup archives; "" disables backup.*
	BackupTimeout time.Duration // bound on one backup.run / restore / push / pull; default 2h
	MeowBin       string        // the installer's `meow` script; "" disables tools.*
	ToolTimeout   time.Duration // bound on one tools job; default 30m
	CredsFile     string        // the installer's credentials file (mode 0600); only the values a job just generated are read from it
	OwnedFile     string        // DBs/accounts the helper created (see owned.go); required with a DB engine
	SELinux       bool          // rhel family: repair /run/nginx.pid's label after `nginx -t`
	Exec          Executor      // runs systemctl / nginx / php-fpm
	Timeout       time.Duration // per-request action timeout; default 60s

	// OpenTarget and ProbeHostKey connect to remote backup targets; nil uses the
	// real network (tests inject fakes).
	OpenTarget   func(context.Context, TargetSpec) (Target, error)
	ProbeHostKey func(context.Context, TargetSpec) (string, error)
}

// ConfigFor derives the directory layout and allowlists from env.json.
// Callers fill AllowedUIDs, WebUID/WebGID and Exec.
func ConfigFor(e *state.Env) Config {
	return Config{
		Units:       Units(e),
		Roots:       []string{e.SitesRoot},
		NginxDir:    filepath.Join(e.NginxConfDir, "conf.d"),
		HtpasswdDir: filepath.Join(e.NginxConfDir, "lemp-htpasswd"),
		CertDir:     filepath.Join(e.NginxConfDir, "lemp-certs"),
		LEDir:       LetsEncryptDir,
		StateFile:   StateFile,
		SitesRoot:   e.SitesRoot,
		SessionDir:  "/var/lib/lemp/sessions",
		WebUser:     e.WebUser,
		PHP:         e.PHP,
		DB:          e.DB,
		OwnedFile:   db.OwnedFile,
		MeowBin:     MeowBin,
		CredsFile:   CredsFile,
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
	// MeowBin is where install.sh puts the installer (MEOW_DIR=/opt/meow-lemp);
	// /usr/local/bin/meow is a symlink to it. The helper flag -meow-bin overrides.
	MeowBin = "/opt/meow-lemp/meow"
	// CredsFile is lib/creds.sh's MEOW_CREDS.
	CredsFile = "/root/.meow-lemp/credentials"
)

// safeRe: config values interpolated into templates (env.json is validated
// on load; this re-checks whatever Config the helper was given).
var safeRe = regexp.MustCompile(`^[A-Za-z0-9/._-]*$`)

type Server struct {
	cfg       Config
	units     map[string]bool
	php       map[string]*state.PHP
	ledger    *db.Ledger
	actions   map[string]func(context.Context, json.RawMessage) (any, error)
	mu        sync.Mutex // actions run one at a time
	ioTimeout time.Duration

	backupRunning atomic.Bool // a backup.run or backup.restore is in flight

	tools *toolState
}

// Units returns the systemd units allowlisted by env.json.
func Units(e *state.Env) []string {
	u := []string{"nginx"}
	for _, p := range e.PHP {
		if p.FPMService != "" {
			u = append(u, p.FPMService)
		}
	}
	if e.DB.Service != "" {
		u = append(u, e.DB.Service)
	}
	return u
}

func New(cfg Config) (*Server, error) {
	if cfg.Exec == nil {
		return nil, errors.New("helper: no executor")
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
	if cfg.MeowBin != "" && !cleanAbs(cfg.MeowBin) {
		return nil, fmt.Errorf("helper: invalid MeowBin %q", cfg.MeowBin)
	}
	if cfg.CredsFile != "" && !cleanAbs(cfg.CredsFile) {
		return nil, fmt.Errorf("helper: invalid CredsFile %q", cfg.CredsFile)
	}
	s := &Server{cfg: cfg, units: map[string]bool{}, ioTimeout: 5 * time.Second, tools: newToolState()}
	for _, u := range cfg.Units {
		if !unitRe.MatchString(u) {
			return nil, fmt.Errorf("helper: invalid unit name %q", u)
		}
		s.units[u] = true
	}
	managed := []string{cfg.NginxDir, cfg.HtpasswdDir, cfg.CertDir, cfg.SessionDir, cfg.OwnedFile, cfg.LEDir, cfg.CronDir, cfg.BackupDir}
	s.php = map[string]*state.PHP{}
	for i := range cfg.PHP {
		p := &cfg.PHP[i]
		s.php[p.Ver] = p
		managed = append(managed, p.PoolDir, p.IniDir)
	}
	ids := map[string]bool{}
	for _, l := range cfg.Logs {
		if !LogIDRe.MatchString(l.ID) || ids[l.ID] || !cleanAbs(l.Path) {
			return nil, fmt.Errorf("helper: invalid or duplicate log %+v", l)
		}
		ids[l.ID] = true
	}
	if cfg.LogDir != "" && !cleanAbs(cfg.LogDir) {
		return nil, fmt.Errorf("helper: invalid LogDir %q", cfg.LogDir)
	}
	for _, d := range append(managed, cfg.SitesRoot) {
		if d != "" && (!filepath.IsAbs(d) || filepath.Clean(d) != d || d == "/") {
			return nil, fmt.Errorf("helper: managed dir must be a clean absolute path other than /: %q", d)
		}
	}
	for _, v := range []string{cfg.WebUser, cfg.SitesRoot, cfg.CertDir, cfg.HtpasswdDir, cfg.SessionDir} {
		if !safeRe.MatchString(v) {
			return nil, fmt.Errorf("helper: unsafe config value %q", v)
		}
	}
	for _, p := range cfg.PHP {
		if !safeRe.MatchString(p.Ver + p.SockDir) {
			return nil, fmt.Errorf("helper: unsafe php config %+v", p)
		}
		if n := len(sockPath(&p, strings.Repeat("a", MaxDomainLen))); n > maxSockPath {
			return nil, fmt.Errorf("helper: php %s sock_dir %q too long: socket path would be %d bytes (max %d)", p.Ver, p.SockDir, n, maxSockPath)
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
		ActionSvcControl:      s.svcControl,
		ActionNginxTestReload: s.nginxTestReload,
		ActionFSWriteAtomic:   s.writeAtomic,

		ActionNginxWriteVhost:  s.writeVhost,
		ActionNginxDeleteVhost: s.deleteVhost,
		ActionNginxFileList:    s.nginxFileList,
		ActionNginxFileRead:    s.nginxFileRead,
		ActionNginxFileTest:    s.nginxFileTest,
		ActionNginxFileSave:    s.nginxFileSave,

		ActionNginxSnippetList:    s.nginxSnippetList,
		ActionNginxSnippetPreview: s.nginxSnippetPreview,
		ActionNginxSnippetApply:   s.nginxSnippetApply,
		ActionNginxSnippetRemove:  s.nginxSnippetRemove,
		ActionSiteScan:            s.siteScan,
		ActionPHPWritePool:        s.writePool,
		ActionPHPDeletePool:       s.deletePool,
		ActionPHPWriteIni:         s.writeIni,

		ActionDBCreate:          s.dbCreate,
		ActionDBDrop:            s.dbDrop,
		ActionDBUserCreate:      s.dbUserCreate,
		ActionDBUserSetPassword: s.dbUserSetPassword,
		ActionDBUserDrop:        s.dbUserDrop,
		ActionDBGrantSet:        s.dbGrantSet,
		ActionDBGrantRevoke:     s.dbGrantRevoke,
		ActionDBList:            s.dbList,
		ActionDBAdopt:           s.dbAdopt,

		ActionCertIssue:  s.certIssue,
		ActionCertRenew:  s.certRenew,
		ActionCertUpload: s.certUpload,
		ActionCertRemove: s.certRemove,
		ActionCertList:   s.certList,

		ActionLogList: s.logList,
		ActionLogTail: s.logTail,

		ActionFSList:   s.fsList,
		ActionFSRead:   s.fsRead,
		ActionFSWrite:  s.fsWrite,
		ActionFSMkdir:  s.fsMkdir,
		ActionFSDelete: s.fsDelete,
		ActionFSRename: s.fsRename,
		ActionFSUpload: s.fsUpload,

		ActionCronWrite: s.cronWrite,

		ActionBackupRun:     s.backupRun,
		ActionBackupList:    s.backupList,
		ActionBackupDelete:  s.backupDelete,
		ActionBackupRestore: s.backupRestore,

		ActionBackupPush:         s.backupPush,
		ActionBackupPull:         s.backupPull,
		ActionBackupRemoteList:   s.backupRemoteList,
		ActionBackupRemoteDelete: s.backupRemoteDelete,
		ActionBackupTargetTest:   s.backupTargetTest,

		ActionSecurityFail2ban: s.fail2ban,
		ActionSecurityFirewall: s.firewall,

		ActionToolsRun:    s.toolsRun,
		ActionToolsStatus: s.toolsStatus,
		ActionToolsList:   s.toolsList,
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
	reply := func(r Response) {
		c.SetWriteDeadline(time.Now().Add(s.ioTimeout))
		json.NewEncoder(c).Encode(r)
	}

	uid, err := peerUID(c)
	if err != nil || !slices.Contains(s.cfg.AllowedUIDs, uid) {
		log.Printf("helper: rejected peer uid=%d err=%v", uid, err)
		reply(Response{Error: errf(CodeForbidden, "peer not allowed")})
		return
	}

	c.SetReadDeadline(time.Now().Add(s.ioTimeout))
	var req Request
	dec := json.NewDecoder(io.LimitReader(c, MaxRequestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		reply(Response{Error: errf(CodeBadRequest, "malformed, oversized or incomplete request")})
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
	var d DomainArgs
	json.Unmarshal(req.Args, &d)
	if !ValidDomain(d.Domain) {
		d.Domain = "-"
	}
	log.Printf("helper: uid=%d action=%q domain=%s result=%s", uid, req.Action, d.Domain, code)
	reply(resp)
}

// timeout bounds one request. certbot runs take longer than the default; they
// get ACMETimeout for the run plus the default for the rest.
func (s *Server) timeout(action string) time.Duration {
	if longRunning[action] {
		return s.cfg.BackupTimeout
	}
	if action == ActionCertIssue || action == ActionCertRenew {
		return s.cfg.ACMETimeout + s.cfg.Timeout
	}
	return s.cfg.Timeout
}

// Handle runs one request. Exposed for tests; the socket path is Serve.
func (s *Server) Handle(ctx context.Context, req Request) Response {
	act, ok := s.actions[req.Action]
	if !ok {
		return Response{Error: errf(CodeUnknownAction, fmt.Sprintf("unknown action %q", req.Action))}
	}
	// Backups run for minutes and are single-flight (backupRunning); they
	// take s.mu only briefly where they touch shared state.
	if !longRunning[req.Action] && !networkOnly[req.Action] {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	out, err := act(ctx, req.Args)
	if err != nil {
		var he *Error
		if !errors.As(err, &he) {
			he = errf(CodeInternal, err.Error())
		}
		return Response{Error: he}
	}
	data, err := json.Marshal(out)
	if err != nil {
		return Response{Error: errf(CodeInternal, err.Error())}
	}
	return Response{OK: true, Data: data}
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
		return v, errf(CodeInvalidArgs, err.Error())
	}
	if dec.More() {
		return v, errf(CodeInvalidArgs, "trailing data after args")
	}
	return v, nil
}
