package helper

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
	"unicode"

	"meow/internal/core/distro"
	"meow/internal/core/osinfo"
	"meow/internal/core/prompt"
	"meow/internal/core/stack/composer"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/laravel"
	"meow/internal/core/stack/login"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/panel"
	"meow/internal/core/stack/php"
	"meow/internal/core/stack/pma"
	"meow/internal/core/stack/site"
	"meow/internal/core/stack/wp"
	"meow/internal/core/state"
	"meow/internal/core/status"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/tune"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
	coreupdate "meow/internal/core/update"
	"meow/internal/core/versions"
)

// Tools run a fixed allowlist of core operations as in-process background jobs.
// Output is kept in memory only (jobs do not survive a helper restart). One
// job runs at a time.

const (
	toolOutputCap = 256 << 10 // retained output bytes (trimmed to this once a quarter over)
	maxToolJobs   = 20        // finished jobs kept for tools.list / tools.status
	maxToolLine   = 8192
)

var (
	toolJobRe = regexp.MustCompile(`^[0-9a-f]{16}$`)
	ansiRe    = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b[@-Z\\\\-_]")
	adminUser = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,60}$`)
)

// toolCatalog is the whole allowlist in display order. wp_install and
// laravel_new create a new site and refuse an existing vhost, so they require
// the domain to be free; the panel imports the site afterwards (site.scan).
var toolCatalog = []ToolSpec{
	{ID: ToolWPInstall, Domain: "new", PHP: true, PMA: true, Admin: true},
	{ID: ToolLaravelNew, Domain: "new", PHP: true, DB: true, PMA: true},
	{ID: ToolPMAInstall},
	{ID: ToolPMAAttach, Domain: "site"},
	{ID: ToolPMARemove},
	{ID: ToolPHPSet, PHP: true, Settings: true},
	{ID: ToolPHPShow, PHP: true},
	{ID: ToolComposerInstall},
	{ID: ToolTuneShow},
	{ID: ToolStatus},
	{ID: ToolVerify},
	{ID: ToolVersions},
}

var toolSpecs = func() map[string]ToolSpec {
	m := make(map[string]ToolSpec, len(toolCatalog))
	for _, sp := range toolCatalog {
		m[sp.ID] = sp
	}
	return m
}()

// ToolSpecs returns the allowlisted tool specifications in catalog order.
func ToolSpecs() []ToolSpec { return slices.Clone(toolCatalog) }

// ToolIDs lists the tool ids tools.run accepts.
func ToolIDs() []string {
	ids := make([]string, 0, len(toolSpecs))
	for id := range toolSpecs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// toolErr: Field is the validated field name and Message is a fixed reason; it never echoes a value.
func toolErr(field, reason string) error {
	return &Error{Code: CodeInvalidArgs, Field: field, Message: reason}
}

func printable(s string) bool {
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// checkTool validates a request against its spec and returns a Getenv function
// carrying the per-tool presets and admin fields without mutating os.Environ.
func (s *Server) checkTool(a ToolRunArgs) (ToolSpec, func(string) string, error) {
	sp, ok := toolSpecs[a.Tool]
	if !ok {
		return sp, nil, toolErr("tool", "unknown tool")
	}
	switch {
	case sp.Domain == "" && a.Domain != "":
		return sp, nil, toolErr("domain", "not used by this tool")
	case sp.Domain != "" && !ValidDomain(a.Domain):
		return sp, nil, toolErr("domain", "must be a valid domain")
	case !sp.PHP && a.PHP != "":
		return sp, nil, toolErr("php", "not used by this tool")
	case a.PHP != "" && s.php[a.PHP] == nil:
		return sp, nil, toolErr("php", "version not installed")
	case !sp.DB && a.DB:
		return sp, nil, toolErr("db", "not used by this tool")
	case a.DB && s.cfg.DB.Engine == "":
		return sp, nil, toolErr("db", "no database server is installed")
	case !sp.PMA && a.PMA:
		return sp, nil, toolErr("pma", "not used by this tool")
	case !sp.Admin && a.Admin != nil:
		return sp, nil, toolErr("admin", "not used by this tool")
	case !sp.Settings && a.Settings != nil:
		return sp, nil, toolErr("settings", "not used by this tool")
	case sp.Settings && len(a.Settings) == 0:
		return sp, nil, toolErr("settings", "at least one setting is required")
	}
	for k, v := range a.Settings {
		if !site.ValidSetting(k, v) {
			return sp, nil, toolErr("settings."+k, "not an allowed setting or value")
		}
	}
	env := map[string]string{
		"MEOW_YES": "1",
	}
	if a.Tool == ToolPMARemove {
		// pma.Manager.Remove asks "Remove phpMyAdmin?" with default n; MEOW_YES answers n, so preset MEOW_REMOVE=y.
		env["MEOW_REMOVE"] = "y"
	}
	if ad := a.Admin; ad != nil {
		switch {
		case !adminUser.MatchString(ad.User):
			return sp, nil, toolErr("admin.user", "1-60 characters: letters, digits and . _ @ -")
		case ad.Email != "" && !ValidEmail(ad.Email):
			return sp, nil, toolErr("admin.email", "must be a valid email address")
		case ad.Password != "" && (len(ad.Password) < 8 || len(ad.Password) > 128 || !printable(ad.Password)):
			return sp, nil, toolErr("admin.password", "8-128 printable characters")
		case len(ad.Title) > 100 || !printable(ad.Title):
			return sp, nil, toolErr("admin.title", "at most 100 printable characters")
		}
		env["MEOW_WP_ADMIN_USER"] = ad.User
		if ad.Email != "" {
			env["MEOW_WP_ADMIN_EMAIL"] = ad.Email
		}
		if ad.Password != "" {
			env["MEOW_WP_ADMIN_PASSWORD"] = ad.Password
		}
		if ad.Title != "" {
			env["MEOW_WP_TITLE"] = ad.Title
		}
	}
	return sp, func(k string) string { return env[k] }, nil
}

// vhostExists: <NginxDir>/<domain>.conf exists (domain is validated).
func (s *Server) vhostExists(domain string) (bool, error) {
	if s.cfg.NginxDir == "" {
		return false, errf(CodeInvalidArgs, "nginx dir not configured")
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
	mu        sync.Mutex
	info      ToolJob
	data      []byte // retained output
	base      int64  // stream offset of data[0]
	masks     []string
	secrets   []ToolSecret // not yet handed out
	credKeys  []credWant
	prevCreds map[string]string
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

// Close cancels a running tools job and waits for it. Call on helper shutdown.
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

// wantedCreds are the values this tool may have generated into the encrypted
// credentials store, and nothing else.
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

// snapshotCreds records existing values for wanted keys before the job starts,
// so harvest only surfaces credentials created or updated by this job.
func (s *Server) snapshotCreds(j *toolJob) {
	if s.cfg.CredsStore == nil || len(j.credKeys) == 0 {
		return
	}
	prev := make(map[string]string, len(j.credKeys))
	for _, w := range j.credKeys {
		if v, ok, err := s.cfg.CredsStore.Get(w.key); err == nil && ok {
			prev[w.key] = v
		}
	}
	j.prevCreds = prev
}

// harvest reads newly generated or updated values from CredsStore (only the
// wanted keys) so they can be shown once.
func (s *Server) harvest(j *toolJob) {
	if s.cfg.CredsStore == nil || len(j.credKeys) == 0 {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, w := range j.credKeys {
		v, ok, err := s.cfg.CredsStore.Get(w.key)
		if err != nil || !ok || v == "" || len(v) > 256 || !printable(v) {
			continue
		}
		if prev, had := j.prevCreds[w.key]; had && prev == v {
			continue
		}
		j.secrets = append(j.secrets, ToolSecret{Label: w.label, Value: v})
		j.masks = append(j.masks, v)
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
	sp, getenv, err := s.checkTool(a)
	if err != nil {
		return nil, err
	}
	switch sp.Domain {
	case "new", "site":
		exists, err := s.vhostExists(a.Domain)
		if err != nil {
			return nil, err
		}
		if sp.Domain == "site" && !exists {
			return nil, errf(CodeInvalidArgs, "domain has no managed vhost")
		}
		if sp.Domain == "new" && exists {
			return nil, errf(CodeConflict, "a vhost for this domain already exists")
		}
	}
	id, err := newJobID()
	if err != nil {
		return nil, errf(CodeInternal, err.Error())
	}
	j := &toolJob{
		info:     ToolJob{ID: id, Tool: a.Tool, Domain: a.Domain, State: ToolRunning, ExitCode: -1, StartedAt: time.Now().UTC()},
		credKeys: wantedCreds(a),
	}
	s.snapshotCreds(j)
	if a.Admin != nil && a.Admin.Password != "" {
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
		w := &lineWriter{on: j.addLine}
		err := s.runTool(ctx, a, getenv, w)
		if err != nil {
			fmt.Fprintf(w, "%v\n", err)
		}
		w.Flush()
		state := ToolOK
		code := 0
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			state = ToolTimeout
			code = -1
		case err != nil:
			state = ToolFailed
			code = 1
			var ee *sys.ExitError
			if errors.As(err, &ee) && ee.Code >= 0 {
				code = ee.Code
			}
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

func (s *Server) runTool(ctx context.Context, a ToolRunArgs, getenv func(string) string, out io.Writer) error {
	if s.cfg.ToolRunner != nil {
		return s.cfg.ToolRunner(ctx, a, getenv, out)
	}
	return s.runCoreTool(ctx, a, getenv, out)
}

func (s *Server) runCoreTool(ctx context.Context, a ToolRunArgs, getenv func(string) string, out io.Writer) error {
	runner := s.cfg.CoreRunner
	if runner == nil {
		runner = sys.Exec{}
	}
	u := ui.New(ui.Options{
		Out:    out,
		Err:    out,
		Runner: runner,
		Colour: false,
	})
	root := s.cfg.Root
	httpClient := &http.Client{Timeout: 30 * time.Second}
	prompter := &prompt.Prompter{UI: u, In: strings.NewReader(""), Getenv: getenv}
	st := state.Store{Root: root}
	layout := nginx.At(root)
	svcMgr := svc.Manager{UI: u, Runner: runner}

	if a.Tool == ToolVerify {
		return coreupdate.VerifyBinary(ctx, coreupdate.VerifyOptions{
			HTTP:   httpClient,
			UI:     u,
			Arch:   runtime.GOARCH,
			BinDir: filepath.Join(root, "usr/local/bin"),
		})
	}

	if a.Tool == ToolVersions {
		info, err := osinfo.Detect(root, runner)
		if err != nil {
			return err
		}
		d, err := distro.New(distro.Options{Info: info, Root: root, Runner: runner, UI: u})
		if err != nil {
			return err
		}
		f := &versions.Finder{
			HTTP:     httpClient,
			Distro:   d,
			UI:       u,
			CacheDir: filepath.Join(root, "var/cache/meow-lemp"),
			Now:      time.Now,
		}
		return f.Show(ctx, out)
	}

	env, err := st.LoadEnv()
	if err != nil {
		return err
	}
	defaultPHP := func() string {
		if len(env.PHP) > 0 {
			return env.PHP[0].Ver
		}
		return ""
	}

	if a.Tool == ToolTuneShow {
		ramMB, cpus := tune.Detect(
			func(p string) ([]byte, error) {
				if root != "" {
					return os.ReadFile(filepath.Join(root, p))
				}
				return os.ReadFile(p)
			},
			runtime.NumCPU,
			0, 0,
		)
		haveDB := env.DB.Engine != ""
		role := "web"
		if haveDB {
			role = "shared"
		}
		in := tune.Inputs{
			RAMMB:   ramMB,
			CPUs:    cpus,
			Role:    role,
			AvgMB:   64,
			HavePHP: len(env.PHP) > 0,
			HaveDB:  haveDB,
			Engine:  env.DB.Engine,
		}
		plan := tune.Calc(in)
		plan.Report(in, out)
		return nil
	}

	info, err := osinfo.Detect(root, runner)
	if err != nil {
		return err
	}
	d, err := distro.New(distro.Options{Info: info, Root: root, Runner: runner, UI: u})
	if err != nil {
		return err
	}
	txnMgr := txn.New(runner, u, d, svcMgr)
	phpCfg := php.Cfg{Ini: php.Ini{D: d, Root: root}, Layout: layout, Txn: txnMgr}
	loginMgr := &login.Manager{Layout: layout, Store: s.cfg.CredsStore}
	pmaMgr := &pma.Manager{
		Root:       root,
		Version:    getenv("MEOW_PMA_VERSION"),
		HTTP:       httpClient,
		Runner:     runner,
		UI:         u,
		Prompter:   prompter,
		Distro:     d,
		Layout:     layout,
		Vhosts:     site.In(layout),
		Txn:        txnMgr,
		Login:      loginMgr,
		DefaultPHP: defaultPHP(),
	}
	composerMgr := &composer.Manager{
		Root:       root,
		HTTP:       httpClient,
		Runner:     runner,
		UI:         u,
		Distro:     d,
		DefaultPHP: defaultPHP(),
		LookPath:   exec.LookPath,
	}

	var dbSrv *db.Server
	if env.DB.Engine != "" {
		ownedPath := filepath.Join(root, db.OwnedFile)
		if root == "" && s.cfg.OwnedFile != "" {
			ownedPath = s.cfg.OwnedFile
		}
		ledger, err := db.NewLedger(ownedPath)
		if err != nil {
			return err
		}
		dbSrv = &db.Server{
			Engine:  env.DB.Engine,
			Service: env.DB.Service,
			Runner:  runner,
			UI:      u,
			Creds:   s.cfg.CredsStore,
			Ledger:  ledger,
		}
		if env.DB.DefaultsFile != "" {
			dbSrv.Args = []string{"--defaults-extra-file=" + env.DB.DefaultsFile, "--batch", "--skip-column-names", "--default-character-set=utf8mb4"}
		}
	}
	var dbProv site.DBProvisioner
	var dbOwned db.Ownership
	if dbSrv != nil {
		dbProv = dbSrv
		if dbSrv.Ledger != nil {
			dbOwned = dbSrv.Ledger
		}
	}
	siteMgr := &site.Manager{
		Runner:   runner,
		UI:       u,
		Prompter: prompter,
		Distro:   d,
		Layout:   layout,
		State:    st,
		Txn:      txnMgr,
		Env:      *env,
		PHPCfg:   phpCfg,
		DB:       dbProv,
		DBOwned:  dbOwned,
		Creds:    s.cfg.CredsStore,
		PMA:      pmaMgr,
	}

	switch a.Tool {
	case ToolPHPShow:
		ver := a.PHP
		if ver == "" {
			ver = defaultPHP()
		}
		if ver == "" {
			return fmt.Errorf("no PHP version installed")
		}
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		for _, r := range phpCfg.Show(ver) {
			fmt.Fprintf(tw, "%s\t%s\n", r.Key, r.Value)
		}
		return tw.Flush()
	case ToolPHPSet:
		ver := a.PHP
		if ver == "" {
			ver = defaultPHP()
		}
		if ver == "" {
			return fmt.Errorf("no PHP version installed")
		}
		return phpCfg.Set(ctx, ver, a.Settings)
	case ToolStatus:
		panelMgr := &panel.Manager{Vhosts: site.In(layout)}
		return status.Show(ctx, status.Deps{
			UI:     u,
			Runner: runner,
			Info:   info,
			Env:    *env,
			Distro: d,
			Sites:  siteMgr,
			PMAInstalled: func() bool {
				return pmaMgr.Installed()
			},
			PanelDomain: func() (string, error) {
				return panelMgr.Domain()
			},
			CertbotInstalled: func() bool {
				_, err := exec.LookPath("certbot")
				return err == nil
			},
		})
	case ToolComposerInstall:
		return composerMgr.Install(ctx, defaultPHP())
	case ToolPMAInstall:
		return pmaMgr.Install(ctx)
	case ToolPMARemove:
		return pmaMgr.Remove(ctx)
	case ToolPMAAttach:
		return pmaMgr.Attach(ctx, a.Domain)
	case ToolWPInstall:
		ver := a.PHP
		if ver == "" {
			ver = defaultPHP()
		}
		wpMgr := &wp.Manager{
			Root:     root,
			HTTP:     httpClient,
			Runner:   runner,
			UI:       u,
			Prompter: prompter,
			Distro:   d,
			Store:    s.cfg.CredsStore,
			Sites:    siteMgr,
			Getenv:   getenv,
		}
		_, err := wpMgr.Install(ctx, site.AddOptions{Domain: a.Domain, PHP: ver, PMA: a.PMA})
		return err
	case ToolLaravelNew:
		ver := a.PHP
		if ver == "" {
			ver = defaultPHP()
		}
		laravelMgr := &laravel.Manager{
			Root:     root,
			Runner:   runner,
			UI:       u,
			Prompter: prompter,
			Distro:   d,
			Composer: composerMgr,
			Sites:    siteMgr,
			DBEngine: env.DB.Engine,
		}
		_, err := laravelMgr.New(ctx, site.AddOptions{Domain: a.Domain, PHP: ver, DB: a.DB, PMA: a.PMA})
		return err
	default:
		return fmt.Errorf("unknown tool %q", a.Tool)
	}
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
