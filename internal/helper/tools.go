package helper

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

// Tools run a fixed allowlist of `meow` subcommands (docs/INIT-CONTRACT.md) as
// background jobs. argv is built here from validated fields, the environment is
// minimal, and output is kept in memory only (jobs do not survive a helper
// restart). One job runs at a time.

const (
	toolOutputCap = 256 << 10 // retained output bytes (trimmed to this once a quarter over)
	maxToolJobs   = 20        // finished jobs kept for tools.list / tools.status
	maxToolLine   = 8192
)

var (
	toolJobRe  = regexp.MustCompile(`^[0-9a-f]{16}$`)
	ansiRe     = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b[@-Z\\\\-_]")
	sizeRe     = regexp.MustCompile(`^[0-9]{1,9}[KMG]$`)
	intRe      = regexp.MustCompile(`^[0-9]{1,10}$`)
	tzRe       = regexp.MustCompile(`^[A-Za-z_]+(?:/[A-Za-z0-9_+-]+)*$`)
	errLevelRe = regexp.MustCompile(`^(?:[0-9]{1,6}|E_[A-Z_]+(?: ?[&|^] ?~?E_[A-Z_]+)*)$`)
	adminUser  = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,60}$`)
)

// PHPSetting is one key `meow php set` accepts (modules/phpcfg.sh
// PHPCFG_KEYS), with the shape of its value.
type PHPSetting struct {
	Key     string `json:"key"`
	Kind    string `json:"kind"` // size | int | onoff | timezone | errlevel
	Example string `json:"example"`
}

// PHPSettings mirrors meow's key allowlist and phpcfg_valid.
var PHPSettings = []PHPSetting{
	{"upload_max_filesize", "size", "128M"},
	{"post_max_size", "size", "140M"},
	{"memory_limit", "size", "256M"},
	{"max_execution_time", "int", "120"},
	{"max_input_time", "int", "120"},
	{"max_input_vars", "int", "5000"},
	{"max_file_uploads", "int", "50"},
	{"session.gc_maxlifetime", "int", "1440"},
	{"date.timezone", "timezone", "Europe/Berlin"},
	{"display_errors", "onoff", "Off"},
	{"opcache.enable", "onoff", "On"},
	{"error_reporting", "errlevel", "E_ALL & ~E_NOTICE"},
}

func validPHPSetting(key, val string) bool {
	for _, s := range PHPSettings {
		if s.Key != key {
			continue
		}
		switch s.Kind {
		case "size":
			return sizeRe.MatchString(val)
		case "int":
			return intRe.MatchString(val)
		case "onoff":
			return val == "On" || val == "Off"
		case "timezone":
			return len(val) <= 64 && tzRe.MatchString(val)
		default:
			return len(val) <= 128 && errLevelRe.MatchString(val)
		}
	}
	return false
}

type toolSpec struct {
	domain   string // "" = takes none; "new" = its vhost must not exist (meow creates it); "site" = its vhost must exist
	php      bool
	db       bool
	pma      bool
	admin    bool
	settings bool
	argv     func(ToolRunArgs) []string
	env      []string // fixed extra environment
}

func flagsTail(a ToolRunArgs) []string {
	var t []string
	if a.PHP != "" {
		t = append(t, "--php", a.PHP)
	}
	if a.DB {
		t = append(t, "--db")
	}
	if a.PMA {
		t = append(t, "--pma")
	}
	return t
}

func fixed(args ...string) func(ToolRunArgs) []string {
	return func(ToolRunArgs) []string { return args }
}

// toolSpecs is the whole allowlist. wp_install and laravel_new are `meow site
// add` in disguise and refuse an existing vhost, so they require the domain
// to be free; the panel imports the site afterwards (site.scan).
var toolSpecs = map[string]toolSpec{
	ToolWPInstall: {domain: "new", php: true, pma: true, admin: true,
		argv: func(a ToolRunArgs) []string { return append([]string{"wp", "install", a.Domain}, flagsTail(a)...) }},
	ToolLaravelNew: {domain: "new", php: true, db: true, pma: true,
		argv: func(a ToolRunArgs) []string { return append([]string{"laravel", "new", a.Domain}, flagsTail(a)...) }},
	ToolPMAInstall: {argv: fixed("pma", "install")},
	// meow pma remove asks "Remove phpMyAdmin?" with default n; MEOW_YES would answer n, so preset the answer.
	ToolPMARemove:       {argv: fixed("pma", "remove"), env: []string{"MEOW_REMOVE=y"}},
	ToolPMAAttach:       {domain: "site", argv: func(a ToolRunArgs) []string { return []string{"pma", "attach", a.Domain} }},
	ToolComposerInstall: {argv: fixed("composer", "install")},
	ToolPHPSet: {php: true, settings: true, argv: func(a ToolRunArgs) []string {
		argv := []string{"php", "set"}
		for _, k := range slices.Sorted(mapsKeys(a.Settings)) {
			argv = append(argv, k+"="+a.Settings[k])
		}
		return append(argv, flagsTail(a)...)
	}},
	ToolPHPShow:  {php: true, argv: func(a ToolRunArgs) []string { return append([]string{"php", "show"}, flagsTail(a)...) }},
	ToolTuneShow: {argv: fixed("tune", "--show")},
	ToolStatus:   {argv: fixed("status")},
	ToolVerify:   {argv: fixed("verify")},
	ToolVersions: {argv: fixed("versions")},
}

func mapsKeys(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// ToolIDs lists the tool ids tools.run accepts.
func ToolIDs() []string {
	ids := make([]string, 0, len(toolSpecs))
	for id := range toolSpecs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// toolErr: messages are "<field>: <reason>" with fixed text; they never echo a value.
func toolErr(field, reason string) error { return errf(CodeInvalidArgs, field+": "+reason) }

func printable(s string) bool {
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// checkTool validates a request against its spec and returns the argv after
// the meow binary and the environment additions carrying the admin fields.
func (s *Server) checkTool(a ToolRunArgs) (toolSpec, []string, []string, error) {
	sp, ok := toolSpecs[a.Tool]
	if !ok {
		return sp, nil, nil, toolErr("tool", "unknown tool")
	}
	switch {
	case sp.domain == "" && a.Domain != "":
		return sp, nil, nil, toolErr("domain", "not used by this tool")
	case sp.domain != "" && !ValidDomain(a.Domain):
		return sp, nil, nil, toolErr("domain", "must be a valid domain")
	case !sp.php && a.PHP != "":
		return sp, nil, nil, toolErr("php", "not used by this tool")
	case a.PHP != "" && s.php[a.PHP] == nil:
		return sp, nil, nil, toolErr("php", "version not installed")
	case !sp.db && a.DB:
		return sp, nil, nil, toolErr("db", "not used by this tool")
	case a.DB && s.cfg.DB.Engine == "":
		return sp, nil, nil, toolErr("db", "no database server is installed")
	case !sp.pma && a.PMA:
		return sp, nil, nil, toolErr("pma", "not used by this tool")
	case !sp.admin && a.Admin != nil:
		return sp, nil, nil, toolErr("admin", "not used by this tool")
	case !sp.settings && a.Settings != nil:
		return sp, nil, nil, toolErr("settings", "not used by this tool")
	case sp.settings && len(a.Settings) == 0:
		return sp, nil, nil, toolErr("settings", "at least one setting is required")
	}
	for k, v := range a.Settings {
		if !validPHPSetting(k, v) {
			return sp, nil, nil, toolErr("settings."+k, "not an allowed setting or value")
		}
	}
	var extra []string
	if ad := a.Admin; ad != nil {
		switch {
		case !adminUser.MatchString(ad.User):
			return sp, nil, nil, toolErr("admin.user", "1-60 characters: letters, digits and . _ @ -")
		case ad.Email != "" && !ValidEmail(ad.Email):
			return sp, nil, nil, toolErr("admin.email", "must be a valid email address")
		case ad.Password != "" && (len(ad.Password) < 8 || len(ad.Password) > 128 || !printable(ad.Password)):
			return sp, nil, nil, toolErr("admin.password", "8-128 printable characters")
		case len(ad.Title) > 100 || !printable(ad.Title):
			return sp, nil, nil, toolErr("admin.title", "at most 100 printable characters")
		}
		extra = append(extra, "MEOW_WP_ADMIN_USER="+ad.User)
		for _, kv := range [][2]string{{"MEOW_WP_ADMIN_EMAIL", ad.Email}, {"MEOW_WP_ADMIN_PASSWORD", ad.Password}, {"MEOW_WP_TITLE", ad.Title}} {
			if kv[1] != "" {
				extra = append(extra, kv[0]+"="+kv[1])
			}
		}
	}
	return sp, sp.argv(a), append(slices.Clone(sp.env), extra...), nil
}

// vhostExists: <NginxDir>/<domain>.conf exists (domain is validated).
func (s *Server) vhostExists(domain string) (bool, error) {
	if s.cfg.NginxDir == "" {
		return false, errf(CodeInvalidArgs, "tools not configured")
	}
	_, err := os.Lstat(filepath.Join(s.cfg.NginxDir, domain+".conf"))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, errf(CodeIO, err.Error())
}

// ---- job state ----

type toolJob struct {
	mu         sync.Mutex
	info       ToolJob
	data       []byte // retained output
	base       int64  // stream offset of data[0]
	masks      []string
	secrets    []ToolSecret // not yet handed out
	credKeys   []credWant
	credsStart int64 // size of the credentials file before the job
}

type credWant struct{ key, label string }

type toolState struct {
	mu      sync.Mutex
	jobs    []*toolJob // oldest first
	running bool
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

func newToolState() *toolState {
	ctx, cancel := context.WithCancel(context.Background())
	return &toolState{ctx: ctx, cancel: cancel}
}

// Close cancels a running tools job (killing meow's process group) and waits
// for it. Call on helper shutdown.
func (s *Server) Close() {
	s.tools.cancel()
	s.tools.wg.Wait()
}

func maskAll(line string, masks []string) string {
	for _, m := range masks {
		if len(m) >= 4 {
			line = strings.ReplaceAll(line, m, strings.Repeat("*", len(m))) // same length: offsets stay valid
		}
	}
	return line
}

func cleanLine(l string) string {
	l = ansiRe.ReplaceAllString(l, "")
	l = strings.ToValidUTF8(l, "?")
	l = strings.Map(func(r rune) rune {
		if r == '\t' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, l)
	return strings.TrimRight(l, " \t")
}

func (j *toolJob) addLine(l string) {
	if l = cleanLine(l); l == "" {
		return
	}
	if len(l) > maxToolLine {
		l = l[:maxToolLine]
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.data = append(j.data, maskAll(l, j.masks)...)
	j.data = append(j.data, '\n')
	if over := len(j.data) - toolOutputCap; over > toolOutputCap/4 {
		if i := bytes.IndexByte(j.data[over:], '\n'); i >= 0 {
			over += i + 1
		}
		j.base += int64(over)
		j.data = append([]byte(nil), j.data[over:]...)
	}
}

func credKeyOf(domain string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, domain)
}

// wantedCreds are the values this tool may have generated into the
// credentials file (lib/creds.sh cred_save keys), and nothing else.
func wantedCreds(a ToolRunArgs) []credWant {
	n := credKeyOf(a.Domain)
	db := []credWant{{n + "_db_name", "Database name"}, {n + "_db_user", "Database user"}, {n + "_db_password", "Database password"}}
	switch a.Tool {
	case ToolWPInstall:
		w := db
		if a.Admin != nil && a.Admin.Password == "" {
			w = append(slices.Clone(db), credWant{"wp_" + n + "_admin_password", "WordPress admin password"})
		}
		return w
	case ToolLaravelNew:
		if a.DB {
			return db
		}
	case ToolPMAInstall:
		return []credWant{{"pma_htpasswd_user", "phpMyAdmin login user"}, {"pma_htpasswd_password", "phpMyAdmin login password"}}
	}
	return nil
}

// credsSize is the credentials file's size, 0 when absent or not trustworthy.
func (s *Server) credsSize() int64 {
	if s.cfg.CredsFile == "" {
		return 0
	}
	fi, err := os.Lstat(s.cfg.CredsFile)
	if err != nil || !credsOK(fi) {
		return 0
	}
	return fi.Size()
}

func credsOK(fi fs.FileInfo) bool {
	st, _ := fi.Sys().(*syscall.Stat_t)
	return fi.Mode().IsRegular() && fi.Mode().Perm()&0o077 == 0 && st != nil && int(st.Uid) == os.Geteuid()
}

// harvest reads the values the job just appended to the credentials file
// (only the wanted keys, only bytes written after the job started) so they can
// be shown once. The file is never returned otherwise.
func (s *Server) harvest(j *toolJob) {
	if s.cfg.CredsFile == "" || len(j.credKeys) == 0 {
		return
	}
	f, err := os.Open(s.cfg.CredsFile)
	if err != nil {
		return
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !credsOK(fi) || fi.Size() < j.credsStart || fi.Size()-j.credsStart > 1<<20 {
		return
	}
	buf := make([]byte, 0, 4096)
	b := bytes.NewBuffer(buf)
	if _, err := f.Seek(j.credsStart, 0); err != nil {
		return
	}
	if _, err := b.ReadFrom(f); err != nil {
		return
	}
	vals := map[string]string{}
	for _, line := range strings.Split(b.String(), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok && v != "" && len(v) <= 256 && printable(v) {
			vals[k] = v
		}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, w := range j.credKeys {
		if v, ok := vals[w.key]; ok {
			j.secrets = append(j.secrets, ToolSecret{Label: w.label, Value: v})
			j.masks = append(j.masks, v)
		}
	}
	// Mask in what was already captured (same length, so offsets hold).
	for _, sec := range j.secrets {
		if len(sec.Value) >= 4 {
			j.data = bytes.ReplaceAll(j.data, []byte(sec.Value), bytes.Repeat([]byte("*"), len(sec.Value)))
		}
	}
}

func newJobID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (s *Server) toolsRun(_ context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[ToolRunArgs](raw)
	if err != nil {
		return nil, err
	}
	te, ok := s.cfg.Exec.(ToolExecutor)
	if s.cfg.MeowBin == "" || !ok {
		return nil, errf(CodeInvalidArgs, "tools not configured")
	}
	sp, argv, extra, err := s.checkTool(a)
	if err != nil {
		return nil, err
	}
	switch sp.domain {
	case "new", "site":
		exists, err := s.vhostExists(a.Domain)
		if err != nil {
			return nil, err
		}
		if sp.domain == "site" && !exists {
			return nil, errf(CodeInvalidArgs, "domain has no managed vhost")
		}
		if sp.domain == "new" && exists {
			return nil, errf(CodeConflict, "a vhost for this domain already exists")
		}
	}
	id, err := newJobID()
	if err != nil {
		return nil, errf(CodeInternal, err.Error())
	}
	env := append([]string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "LC_ALL=C", "NO_COLOR=1", "MEOW_YES=1"}, extra...)
	j := &toolJob{info: ToolJob{ID: id, Tool: a.Tool, Domain: a.Domain, State: ToolRunning, ExitCode: -1, StartedAt: time.Now().UTC()},
		credKeys: wantedCreds(a), credsStart: s.credsSize()}
	if a.Admin != nil && a.Admin.Password != "" { // the only secret passed in env
		j.masks = append(j.masks, a.Admin.Password)
	}

	t := s.tools
	t.mu.Lock()
	if t.running || t.ctx.Err() != nil {
		t.mu.Unlock()
		return nil, errf(CodeBusy, "another tool is still running")
	}
	t.running = true
	t.jobs = append(t.jobs, j)
	if len(t.jobs) > maxToolJobs {
		t.jobs = t.jobs[len(t.jobs)-maxToolJobs:]
	}
	t.wg.Add(1)
	t.mu.Unlock()

	go func() {
		defer t.wg.Done()
		ctx, cancel := context.WithTimeout(t.ctx, s.cfg.ToolTimeout)
		defer cancel()
		code, err := te.RunTool(ctx, env, j.addLine, s.cfg.MeowBin, argv...)
		state := ToolOK
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			state = ToolTimeout
		case err != nil:
			state = ToolFailed
		}
		if state == ToolOK {
			s.harvest(j)
		}
		now := time.Now().UTC()
		j.mu.Lock()
		j.info.State, j.info.ExitCode, j.info.FinishedAt = state, code, &now
		j.mu.Unlock()
		t.mu.Lock()
		t.running = false
		t.mu.Unlock()
	}()
	return ToolRunResult{Job: id}, nil
}

func (t *toolState) find(id string) *toolJob {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, j := range t.jobs {
		if j.info.ID == id {
			return j
		}
	}
	return nil
}

func (s *Server) toolsStatus(_ context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[ToolStatusArgs](raw)
	if err != nil {
		return nil, err
	}
	if !toolJobRe.MatchString(a.Job) || a.Offset < 0 {
		return nil, errf(CodeInvalidArgs, "invalid job or offset")
	}
	j := s.tools.find(a.Job)
	if j == nil {
		return nil, errf(CodeNotFound, "no such job")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	res := ToolStatusResult{ToolJob: j.info, NextOffset: j.base + int64(len(j.data))}
	off := a.Offset
	if off < j.base {
		off, res.Truncated = j.base, true
	}
	if off > res.NextOffset {
		off = res.NextOffset
	}
	res.Offset = off
	res.Output = string(j.data[off-j.base:])
	if j.info.State != ToolRunning && len(j.secrets) > 0 {
		res.Secrets, j.secrets = j.secrets, nil // handed out once
	}
	return res, nil
}

func (s *Server) toolsList(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	t := s.tools
	t.mu.Lock()
	defer t.mu.Unlock()
	res := ToolListResult{Jobs: make([]ToolJob, 0, len(t.jobs))}
	for i := len(t.jobs) - 1; i >= 0; i-- {
		j := t.jobs[i]
		j.mu.Lock()
		res.Jobs = append(res.Jobs, j.info)
		j.mu.Unlock()
	}
	return res, nil
}
