// Status displays installed stack services, sites, and extras
// (port of init/lib/status.sh).
package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"meow/internal/core/buildinfo"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/pma"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// ErrStatusUnconfigured is returned when the host has no installation marker.
var ErrStatusUnconfigured = errors.New("meow has not set up this server yet. Run: meow install")

// StatusDistro is what status needs from the distro adapter.
type StatusDistro interface {
	PHPFPMService(ver string) string
}

// statusSites lists managed nginx sites.
type statusSites interface {
	List() ([]site.Entry, error)
}

type statusDeps struct {
	Runner           sys.Runner
	Info             sys.OSInfo
	Env              state.Env
	Distro           StatusDistro
	Sites            statusSites
	PMAInstalled     func() bool
	CertbotInstalled func() bool
}

// ServiceStatus describes the runtime status of a single stack service.
type ServiceStatus struct {
	Name    string
	Unit    string
	Version string
	State   string
	Active  bool
}

// StatusReport holds the collected runtime state of the LEMP stack.
type StatusReport struct {
	OS          sys.OSInfo
	Nginx       ServiceStatus
	DB          *ServiceStatus
	PHP         []ServiceStatus
	Sites       []site.Entry
	Certbot     bool
	PhpMyAdmin  bool
	PanelDomain string
	PanelActive bool
}

// Services returns all stack services in display order: nginx, optional DB, and PHP-FPMs.
func (r *StatusReport) Services() []ServiceStatus {
	svcs := make([]ServiceStatus, 0, 2+len(r.PHP))
	svcs = append(svcs, r.Nginx)
	if r.DB != nil {
		svcs = append(svcs, *r.DB)
	}
	svcs = append(svcs, r.PHP...)
	return svcs
}

// CollectStatus reads installed configuration and runtime status without
// initializing the database manager or changing host files.
func (s *Stack) CollectStatus(ctx context.Context) (*StatusReport, error) {
	env := s.Env
	if env == nil {
		if _, err := os.Stat(s.opts.State.File()); errors.Is(err, os.ErrNotExist) {
			return nil, ErrStatusUnconfigured
		} else if err != nil {
			return nil, err
		}
	}
	d, err := s.EnsureDistro()
	if err != nil {
		return nil, err
	}
	if env == nil {
		env, err = s.opts.State.LoadEnv()
		if err != nil {
			return nil, err
		}
	}

	pma := pma.Manager{Root: s.opts.Root}
	return collectStatus(ctx, statusDeps{
		Runner:       s.opts.Runner,
		Info:         s.Info,
		Env:          *env,
		Distro:       d,
		Sites:        &site.Manager{Layout: s.Layout, State: s.opts.State, Env: *env},
		PMAInstalled: pma.Installed,
		CertbotInstalled: func() bool {
			_, err := s.opts.LookPath("certbot")
			return err == nil
		},
	})
}

// Status prints the system, service, site, and extras status report.
func (s *Stack) Status(ctx context.Context) error {
	rep, err := s.CollectStatus(ctx)
	if err != nil {
		return err
	}
	printStatus(rep, s.opts.UI, s.opts.Runner)
	return nil
}

func collectStatus(ctx context.Context, deps statusDeps) (*StatusReport, error) {
	nginxState, nginxActive := svcState(ctx, deps.Runner, "nginx")
	rep := &StatusReport{
		OS: deps.Info,
		Nginx: ServiceStatus{
			Name:    "nginx",
			Unit:    "nginx",
			Version: NginxVersion(ctx, deps.Runner),
			State:   nginxState,
			Active:  nginxActive,
		},
	}

	if deps.Env.DB.Engine != "" {
		dbv := ""
		if deps.Runner != nil {
			dbv = db.Server{
				Engine:     deps.Env.DB.Engine,
				Service:    deps.Env.DB.Service,
				ClientPath: deps.Env.DB.Client,
				Runner:     deps.Runner,
			}.Version(ctx)
		}
		dbSvc := DBServiceUnit(&deps.Env)
		dbState, dbActive := svcState(ctx, deps.Runner, dbSvc)
		rep.DB = &ServiceStatus{
			Name:    deps.Env.DB.Engine,
			Unit:    dbSvc,
			Version: dbv,
			State:   dbState,
			Active:  dbActive,
		}
	}

	for _, p := range deps.Env.PHP {
		if p.Ver == "" {
			continue
		}
		fpmSvc := PHPServiceUnit(deps.Distro, p)
		st, active := svcState(ctx, deps.Runner, fpmSvc)
		rep.PHP = append(rep.PHP, ServiceStatus{
			Name:    "php",
			Unit:    fpmSvc,
			Version: p.Ver,
			State:   st,
			Active:  active,
		})
	}

	if deps.Sites != nil {
		entries, err := deps.Sites.List()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		rep.Sites = entries
	}

	if deps.CertbotInstalled != nil {
		rep.Certbot = deps.CertbotInstalled()
	} else if _, err := exec.LookPath("certbot"); err == nil {
		rep.Certbot = true
	}

	rep.PhpMyAdmin = deps.PMAInstalled != nil && deps.PMAInstalled()

	for _, entry := range rep.Sites {
		if entry.Type == "panel" {
			rep.PanelDomain = entry.Domain
			_, rep.PanelActive = svcState(ctx, deps.Runner, "meow-panel")
			break
		}
	}

	return rep, nil
}

func printStatus(rep *StatusReport, u *ui.UI, runner sys.Runner) {
	if u == nil {
		u = ui.New(ui.Options{Runner: runner})
	}

	u.Title("meow-lemp status " + buildinfo.Version)
	u.Info("OS: %s %s (%s, %s)", rep.OS.ID, rep.OS.Version, rep.OS.Family, rep.OS.Arch)

	row(u, rep.Nginx.State, fmt.Sprintf("nginx: %s [%s]", rep.Nginx.Version, rep.Nginx.State))

	if rep.DB != nil {
		dbv := rep.DB.Version
		if dbv == "" {
			dbv = "?"
		}
		row(u, rep.DB.State, fmt.Sprintf("%s: %s [%s]", rep.DB.Name, dbv, rep.DB.State))
	} else {
		u.Info("database: none")
	}

	for _, p := range rep.PHP {
		row(u, p.State, fmt.Sprintf("PHP %s [%s]", p.Version, p.State))
	}

	u.Title("Sites")
	if len(rep.Sites) == 0 {
		u.Info("No sites yet. Add one: meow site add DOMAIN")
	} else {
		rows := make([]string, 0, len(rep.Sites)+1)
		rows = append(rows, "DOMAIN|TYPE|PHP|ROOT")
		for _, e := range rep.Sites {
			phpVer := e.PHP
			if phpVer == "" {
				phpVer = "-"
			}
			rows = append(rows, fmt.Sprintf("%s|%s|php %s|%s", e.Domain, e.Type, phpVer, e.Root))
		}
		u.Table(rows...)
	}

	u.Title("Extras")
	u.Info("certbot: %s", yesNo(rep.Certbot))
	u.Info("phpMyAdmin: %s", yesNo(rep.PhpMyAdmin))

	panel := "no"
	if rep.PanelDomain != "" {
		panel = rep.PanelDomain
	}
	u.Info("panel: %s", panel)
}

// DBServiceUnit returns the systemd unit name for the configured database, or "".
func DBServiceUnit(env *state.Env) string {
	if env == nil {
		return ""
	}
	if env.DB.Service != "" {
		return env.DB.Service
	}
	return env.DB.Engine
}

// PHPServiceUnit returns the systemd unit name for a PHP-FPM entry, or "".
func PHPServiceUnit(d StatusDistro, p state.PHP) string {
	if d != nil && p.Ver != "" {
		if unit := d.PHPFPMService(p.Ver); unit != "" {
			return unit
		}
	}
	return p.FPMService
}

// PHPServiceUnits returns the non-empty systemd unit names for all PHP entries in env.
func PHPServiceUnits(env *state.Env, d StatusDistro) []string {
	if env == nil {
		return nil
	}
	var units []string
	for _, p := range env.PHP {
		if p.Ver == "" && p.FPMService == "" {
			continue
		}
		if unit := PHPServiceUnit(d, p); unit != "" {
			units = append(units, unit)
		}
	}
	return units
}

func svcState(ctx context.Context, r sys.Runner, unit string) (string, bool) {
	if r == nil || unit == "" {
		return "", false
	}
	res, err := r.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"is-active", unit}})
	st := strings.TrimSpace(string(res.Stdout))
	return st, err == nil && (st == "" || st == "active")
}

// NginxVersion returns the installed nginx version string, or "".
func NginxVersion(ctx context.Context, r sys.Runner) string {
	if r == nil {
		return ""
	}
	res, err := r.Run(ctx, sys.Cmd{Name: "nginx", Args: []string{"-v"}})
	out := strings.TrimSpace(string(res.Stdout) + string(res.Stderr))
	if out == "" && err != nil {
		return ""
	}
	if i := strings.LastIndex(out, "nginx/"); i >= 0 {
		v := strings.TrimSpace(out[i+len("nginx/"):])
		if nl := strings.IndexAny(v, "\r\n"); nl >= 0 {
			v = strings.TrimSpace(v[:nl])
		}
		return v
	}
	if err != nil {
		return ""
	}
	return out
}

func row(u *ui.UI, state, text string) {
	fmt.Fprintf(u.Stdout(), "  %s %s\n", u.Dot(state), text)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
