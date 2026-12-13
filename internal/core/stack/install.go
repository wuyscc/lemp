package stack

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"meow/internal/core/applog"
	"meow/internal/core/hostdb"
	"meow/internal/core/packages"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/php"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// InstallPlan describes the non-interactive selections for a fresh stack install.
type InstallPlan struct {
	NginxTrack          string
	DBEngine            string
	DBVersion           string
	PHPVersions         []string // first selected version is primary
	AllowEOLPHPVersions []string // selected versions approved for legacy installation
	TuneRole            string
	UpgradePackages     bool
}

// InstallResult summarizes the installed stack components.
type InstallResult struct {
	NginxVersion string
	DBEngine     string
	DBVersion    string
	DBService    string
	PHPVersion   string
	PHPVersions  []string
}

// InstallProgress describes an installer milestone or its current activity.
type InstallProgress struct {
	ID, Name, Detail string
	Next             string // next milestone when the plan determines it
	State            InstallProgressState
	ReadOnly         bool // the milestone only checks existing state
	DetailShown      bool // the installer displays this activity in its own heading
}

type InstallProgressState string

const (
	InstallRunning   InstallProgressState = "Running"
	InstallDone      InstallProgressState = "Done"
	InstallSkipped   InstallProgressState = "Skipped"
	InstallFailed    InstallProgressState = "Failed"
	InstallStopped   InstallProgressState = "Stopped"
	InstallAttention InstallProgressState = "Needs attention"
	InstallPreviewed InstallProgressState = "Previewed"
)

type installProgress struct {
	ui     *ui.UI
	report func(InstallProgress)
	active InstallProgress
}

const fail2banPhaseName = "Configuring fail2ban"

// InstallFinalizePhase marks the last core milestone.
const InstallFinalizePhase = "finalize"

// Milestones a fresh install and a resumed install each report, in order.
// Progress output numbers them, so keep these lists in step with install and
// ResumeInstallWithProgress.
var (
	InstallPhases       = []string{"check", "system", "nginx", "database", "php", "checkpoint", "tune", "isolation", "fail2ban", InstallFinalizePhase}
	ResumeInstallPhases = []string{"resume", "tune", "isolation", "fail2ban", InstallFinalizePhase}
)

func (p *installProgress) emit(event InstallProgress) {
	if p.report != nil {
		p.report(event)
	} else if p.ui != nil {
		if event.DetailShown {
			return
		}
		if event.Detail != "" {
			p.ui.Info("%s", event.Detail)
		} else if event.State == InstallRunning {
			p.ui.Title(event.Name)
		} else if event.State == InstallDone || event.State == InstallPreviewed {
			p.ui.OK("%s", event.Name)
		} else {
			p.ui.Info("%s: %s", event.State, event.Name)
		}
	}
}

func (p *installProgress) enter(id, name, next string) {
	p.enterPhase(InstallProgress{ID: id, Name: name, Next: next})
}

func (p *installProgress) enterPhase(phase InstallProgress) {
	p.finish(nil)
	phase.State = InstallRunning
	p.active = phase
	p.emit(phase)
}

func (p *installProgress) detail(detail string) {
	event := p.active
	event.Detail = detail
	p.emit(event)
}

func (p *installProgress) installerHeading(detail string) {
	event := p.active
	event.Detail = detail
	event.DetailShown = true
	p.emit(event)
}

func (p *installProgress) finish(err error) {
	state := InstallDone
	if errors.Is(err, context.Canceled) {
		state = InstallStopped
	} else if err != nil {
		state = InstallFailed
	}
	p.complete(state)
}

func (p *installProgress) complete(state InstallProgressState) {
	if p.active.ID == "" {
		return
	}
	event := p.active
	if state == InstallDone && p.ui != nil && p.ui.DryRun() {
		state = InstallPreviewed
	}
	event.State = state
	event.Next = ""
	p.active = InstallProgress{}
	p.emit(event)
}

func (s *Stack) step(msg string) {
	if s.opts.UI != nil {
		s.opts.UI.Step(msg)
	}
}

func (s *Stack) info(format string, args ...any) {
	if s.opts.UI != nil {
		s.opts.UI.Info(format, args...)
	}
}

// PreflightDB checks that no conflicting database service is already running.
func (s *Stack) PreflightDB(ctx context.Context, engine string) error {
	var want string
	switch engine {
	case "mariadb":
		want = "mariadb"
	case "mysql":
		d, err := s.EnsureDistro()
		if err != nil {
			return err
		}
		want = d.MySQLService()
	default:
		return nil
	}
	for _, svcName := range []string{"mariadb", "mysql", "mysqld"} {
		if !s.Svc.Active(ctx, svcName) {
			continue
		}
		realName := svcName
		if res, err := s.opts.Runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"show", "-p", "Id", "--value", svcName}}); err == nil {
			if id := strings.TrimSpace(string(res.Stdout)); id != "" {
				realName = strings.TrimSuffix(id, ".service")
			}
		}
		if realName == want {
			continue
		}
		return fmt.Errorf("a different database server is already running (%s); remove it first or choose 'none'", realName)
	}
	return nil
}

// Install performs a non-interactive LEMP installation on a host whose
// freshness the caller has verified.
func (s *Stack) Install(ctx context.Context, plan InstallPlan) (InstallResult, error) {
	return s.install(ctx, plan, false, nil)
}

// CheckInstallFresh checks whether the host can start a new install without
// writing state. A verified checkpoint is reported as an InstallInterruptedError.
func (s *Stack) CheckInstallFresh(ctx context.Context) error {
	if _, err := s.EnsureDistro(); err != nil {
		return err
	}
	checker := FreshChecker{
		Distro: s.Distro, Svc: s.Svc, State: s.opts.State, Runner: s.opts.Runner, Root: s.opts.Root,
	}
	return s.withInstallRecovery(checker.Check(ctx))
}

// InstallFresh checks freshness under the install lock before changing the host.
func (s *Stack) InstallFresh(ctx context.Context, plan InstallPlan) (InstallResult, error) {
	return s.InstallFreshWithProgress(ctx, plan, nil)
}

// InstallFreshWithProgress runs a fresh install and reports each core phase
// synchronously as work starts and finishes. A nil reporter preserves plain output.
func (s *Stack) InstallFreshWithProgress(ctx context.Context, plan InstallPlan, report func(InstallProgress)) (InstallResult, error) {
	return s.install(ctx, plan, true, report)
}

func (s *Stack) installDryRun() (bool, error) {
	// The UI controls preview behavior in the package and service installers.
	dry := s.opts.UI != nil && s.opts.UI.DryRun()
	if s.opts.DryRun && !dry {
		return false, fmt.Errorf("installing in dry-run mode requires a dry-run UI")
	}
	return dry, nil
}

func (s *Stack) install(ctx context.Context, plan InstallPlan, checkFresh bool, report func(InstallProgress)) (_ InstallResult, err error) {
	progress := &installProgress{ui: s.opts.UI, report: report}
	progress.enterPhase(InstallProgress{ID: "check", Name: "Checking the server", Next: "Prepare the system", ReadOnly: true})
	defer func() { progress.finish(err) }()
	dry, err := s.installDryRun()
	if err != nil {
		return InstallResult{}, err
	}
	plan.PHPVersions = dedupStrings(plan.PHPVersions)
	for _, version := range plan.PHPVersions {
		if !php.ValidVersion(version) {
			return InstallResult{}, fmt.Errorf("invalid PHP version %q (expected like 8.3)", version)
		}
	}
	if _, err := s.EnsureDistro(); err != nil {
		return InstallResult{}, fmt.Errorf("detecting the host OS: %w", err)
	}

	if !dry {
		lockCtx, unlock, err := s.opts.State.LockInstall(ctx)
		if err != nil {
			return InstallResult{}, fmt.Errorf("locking stack installation: %w", err)
		}
		defer unlock()
		ctx = lockCtx
	}
	if checkFresh {
		if err := s.CheckInstallFresh(ctx); err != nil {
			return InstallResult{}, err
		}
	}

	if len(plan.PHPVersions) != 0 {
		finder := s.VersionsFinder(false)
		for _, version := range plan.PHPVersions {
			if err := finder.ValidatePHPInstall(ctx, version, slices.Contains(plan.AllowEOLPHPVersions, version)); err != nil {
				return InstallResult{}, err
			}
		}
	}

	envIn, err := s.provisionInstall(ctx, plan, progress)
	if err != nil {
		return InstallResult{}, err
	}
	progress.enter("checkpoint", "Saving the recovery checkpoint", "Tune for this server")
	if dry {
		progress.complete(InstallSkipped)
	}
	if err := s.publishInstallEnv(envIn, plan, dry); err != nil {
		return InstallResult{}, s.withInstallRecovery(err)
	}
	res, err := s.finishInstall(ctx, plan, dry, progress)
	if !dry {
		err = s.withInstallRecovery(err)
	}
	return res, err
}

func (s *Stack) provisionInstall(ctx context.Context, plan InstallPlan, progress *installProgress) (state.EnvInput, error) {
	d := s.Distro
	progress.enter("system", "Preparing the system", "Install nginx")
	if plan.UpgradePackages {
		progress.detail("Upgrading installed OS packages")
		if err := d.PkgUpgrade(ctx); err != nil {
			return state.EnvInput{}, fmt.Errorf("upgrading installed OS packages: %w", err)
		}
	}
	progress.detail("Installing base packages")
	if err := d.Base(ctx); err != nil {
		return state.EnvInput{}, fmt.Errorf("preparing the system: %w", err)
	}
	if _, err := s.opts.LookPath("jq"); err != nil {
		if err := d.PkgInstall(ctx, "Installing jq", "jq"); err != nil {
			return state.EnvInput{}, fmt.Errorf("installing jq: %w", err)
		}
	}

	next := "Install PHP"
	if plan.DBEngine == "mariadb" || plan.DBEngine == "mysql" {
		next = "Install the database"
	}
	progress.enter("nginx", fmt.Sprintf("Installing nginx (%s)", plan.NginxTrack), next)
	if err := (nginx.Installer{D: d, S: s.Svc, UI: s.opts.UI, State: s.opts.State, Track: plan.NginxTrack}).Install(ctx); err != nil {
		return state.EnvInput{}, fmt.Errorf("installing nginx: %w", err)
	}

	progress.enter("database", "Installing the database", "Install PHP")
	dbEngine := plan.DBEngine
	var dbService string
	switch dbEngine {
	case "mariadb":
		progress.installerHeading("MariaDB " + plan.DBVersion)
		srv, err := (db.Installer{D: d, S: s.Svc, UI: s.opts.UI, Runner: s.opts.Runner, Creds: s.opts.Creds}).InstallMariaDB(ctx, plan.DBVersion)
		if err != nil {
			return state.EnvInput{}, fmt.Errorf("installing MariaDB: %w", err)
		}
		dbService = srv.Service
		s.DB = &srv
	case "mysql":
		progress.installerHeading("MySQL " + plan.DBVersion)
		srv, err := (db.Installer{D: d, S: s.Svc, UI: s.opts.UI, Runner: s.opts.Runner, Creds: s.opts.Creds}).InstallMySQL(ctx, plan.DBVersion)
		if err != nil {
			return state.EnvInput{}, fmt.Errorf("installing MySQL: %w", err)
		}
		dbService = srv.Service
		s.DB = &srv
	default:
		dbEngine = ""
		progress.complete(InstallSkipped)
	}

	progress.enter("php", "Installing PHP", "Save the recovery checkpoint")
	phpEntries := make([]state.PHP, 0, len(plan.PHPVersions))
	for i, ver := range plan.PHPVersions {
		title := fmt.Sprintf("PHP %s (%d of %d)", ver, i+1, len(plan.PHPVersions))
		progress.installerHeading(title)
		if err := s.PHPInstaller().InstallWithTitle(ctx, ver, title); err != nil {
			return state.EnvInput{}, fmt.Errorf("installing PHP %s: %w", ver, err)
		}
		phpEntries = append(phpEntries, s.phpEntry(ver))
	}

	return state.EnvInput{
		Family:    s.Info.Family,
		OSID:      s.Info.ID,
		OSVersion: s.Info.Version,
		NginxDir:  s.Layout.Dir,
		WebUser:   nginx.WebUser,
		DBEngine:  dbEngine,
		DBService: dbService,
		PHP:       phpEntries,
	}, nil
}

func (s *Stack) finishInstall(ctx context.Context, plan InstallPlan, dry bool, progress *installProgress) (InstallResult, error) {
	progress.enter("tune", "Tuning for this server", "Prepare site isolation")
	if err := s.restrictDBNetwork(ctx, dry); err != nil {
		return InstallResult{}, fmt.Errorf("restricting the database to local connections: %w", err)
	}
	if err := s.TuneAll(ctx, TuneOptions{Role: plan.TuneRole}); err != nil {
		return InstallResult{}, fmt.Errorf("tuning the stack: %w", err)
	}
	progress.enter("isolation", "Preparing site isolation", "Configure fail2ban")
	if dry {
		progress.complete(InstallSkipped)
	} else {
		if err := s.Isolation().Enable(ctx); err != nil {
			return InstallResult{}, fmt.Errorf("preparing site isolation: %w", err)
		}
	}
	active, _, _ := s.Distro.FirewallStatus(ctx)
	sshPort := DetectSSHPort(s.opts.Root, ctx, s.opts.Runner)
	progress.enter("fail2ban", fail2banPhaseName, "Finalize the core stack")
	if err := s.configureFail2ban(ctx, sshPort, dry, active); err != nil {
		return InstallResult{}, fmt.Errorf("configuring Fail2Ban: %w", err)
	}
	progress.enter(InstallFinalizePhase, "Finalizing the core stack", "")
	if !dry {
		progress.detail("Configuring log retention")
		if err := applog.InstallRetention(s.opts.Root); err != nil {
			return InstallResult{}, fmt.Errorf("installing log retention: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return InstallResult{}, fmt.Errorf("marking the stack installed: %w", err)
		}
		progress.detail("Preparing the shared state database")
		if err := hostdb.Initialize(ctx, s.opts.Root); err != nil {
			return InstallResult{}, fmt.Errorf("initializing host state: %w", err)
		}
		if err := hostdb.InstallSchedule(ctx, s.opts.Root, s.opts.Runner); err != nil {
			return InstallResult{}, err
		}
		progress.detail("Recording the completed installation")
		store := s.opts.State
		if err := store.WriteInstalled(false); err != nil {
			return InstallResult{}, fmt.Errorf("marking the stack installed: %w", err)
		}
		// The installed marker wins even if checkpoint cleanup fails.
		if err := store.ClearInstallCheckpoint(); err != nil {
			s.info("Could not remove the install checkpoint: %v", err)
		}
		progress.detail("Checking LEMP package updates")
		s.seedPackageCache(ctx)
		if err := packages.InstallSchedule(ctx, s.opts.Root, s.opts.Runner); err != nil {
			s.info("Could not schedule LEMP package checks: %v", err)
		}
	}

	return InstallResult{
		NginxVersion: NginxVersion(ctx, s.opts.Runner),
		DBEngine:     s.Env.DB.Engine,
		DBVersion:    plan.DBVersion,
		DBService:    s.Env.DB.Service,
		PHPVersion:   s.DefaultPHP(),
		PHPVersions:  plan.PHPVersions,
	}, nil
}

func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}
