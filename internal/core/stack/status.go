// Package status displays installed stack services, sites, and extras
// (port of init/lib/status.sh).
package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"meow/internal/core/stack/db"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// StatusDistro is what status needs from the distro adapter.
type StatusDistro interface {
	PHPFPMService(ver string) string
}

// StatusSites lists managed nginx sites.
type StatusSites interface {
	List() ([]site.Entry, error)
}

// StatusDeps supplies the collaborators and state needed by ShowStatus.
type StatusDeps struct {
	UI               *ui.UI
	Runner           sys.Runner
	Info             sys.OSInfo
	Env              state.Env
	Distro           StatusDistro
	Sites            StatusSites
	PMAInstalled     func() bool
	PanelDomain      func() (string, error)
	CertbotInstalled func() bool
}

// ShowStatus prints the system, service, site, and extras status report.
func ShowStatus(ctx context.Context, deps StatusDeps) error {
	u := deps.UI
	if u == nil {
		u = ui.New(ui.Options{Runner: deps.Runner})
	}

	u.Title("meow-lemp status")
	u.Info("OS: %s %s (%s, %s)", deps.Info.ID, deps.Info.Version, deps.Info.Family, deps.Info.Arch)

	nginxState := svcState(ctx, deps.Runner, "nginx")
	row(u, nginxState, fmt.Sprintf("nginx: %s [%s]", nginxVersion(ctx, deps.Runner), nginxState))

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
		if dbv == "" {
			dbv = "?"
		}
		dbSvc := deps.Env.DB.Service
		if dbSvc == "" {
			dbSvc = deps.Env.DB.Engine
		}
		dbState := svcState(ctx, deps.Runner, dbSvc)
		row(u, dbState, fmt.Sprintf("%s: %s [%s]", deps.Env.DB.Engine, dbv, dbState))
	} else {
		u.Info("database: none")
	}

	for _, p := range deps.Env.PHP {
		if p.Ver == "" {
			continue
		}
		fpmSvc := ""
		if deps.Distro != nil {
			fpmSvc = deps.Distro.PHPFPMService(p.Ver)
		}
		if fpmSvc == "" {
			fpmSvc = p.FPMService
		}
		st := svcState(ctx, deps.Runner, fpmSvc)
		row(u, st, fmt.Sprintf("PHP %s [%s]", p.Ver, st))
	}

	u.Title("Sites")
	var entries []site.Entry
	if deps.Sites != nil {
		var err error
		entries, err = deps.Sites.List()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if len(entries) == 0 {
		u.Info("No sites yet. Add one: meow site add DOMAIN")
	} else {
		rows := make([]string, 0, len(entries)+1)
		rows = append(rows, "DOMAIN|TYPE|PHP|ROOT")
		for _, e := range entries {
			phpVer := e.PHP
			if phpVer == "" {
				phpVer = "-"
			}
			rows = append(rows, fmt.Sprintf("%s|%s|php %s|%s", e.Domain, e.Type, phpVer, e.Root))
		}
		u.Table(rows...)
	}

	u.Title("Extras")
	certbotOK := false
	if deps.CertbotInstalled != nil {
		certbotOK = deps.CertbotInstalled()
	} else if _, err := exec.LookPath("certbot"); err == nil {
		certbotOK = true
	}
	u.Info("certbot: %s", yesNo(certbotOK))

	pmaOK := deps.PMAInstalled != nil && deps.PMAInstalled()
	u.Info("phpMyAdmin: %s", yesNo(pmaOK))

	panel := "no"
	if deps.PanelDomain != nil {
		dom, err := deps.PanelDomain()
		if err != nil {
			return err
		}
		if dom != "" {
			panel = dom
		}
	}
	u.Info("panel: %s", panel)

	return nil
}

func svcState(ctx context.Context, r sys.Runner, unit string) string {
	if r == nil || unit == "" {
		return ""
	}
	res, _ := r.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"is-active", unit}})
	return strings.TrimSpace(string(res.Stdout))
}

func nginxVersion(ctx context.Context, r sys.Runner) string {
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
