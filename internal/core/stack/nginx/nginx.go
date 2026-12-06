// Package nginx installs nginx from nginx.org and owns its on-disk layout
// (port of init/modules/nginx.sh): the same layout on every distro family.
package nginx

import (
	"context"
	"fmt"
	"path/filepath"

	"meow/internal/core/effects"
	"meow/internal/core/state"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// WebUser is the user nginx.org's package runs workers as.
const WebUser = "nginx"

const defaultDir = "/etc/nginx"

// Layout is nginx's config directory; every path meow reads or writes under
// it comes from here. The zero value means /etc/nginx. Dir is final: it is
// used exactly as given, so a caller with a Root prefix builds the Layout with At.
type Layout struct{ Dir string }

// At is the Layout of an nginx whose config lives under root (root "" = the
// real system).
func At(root string) Layout { return Layout{Dir: filepath.Join(root, defaultDir)} }

func (l Layout) dir() string {
	if l.Dir == "" {
		return defaultDir
	}
	return l.Dir
}

// MainConf is nginx.conf.
func (l Layout) MainConf() string { return l.dir() + "/nginx.conf" }

// VhostDir is conf.d, which nginx.org's nginx.conf includes.
func (l Layout) VhostDir() string { return l.dir() + "/conf.d" }

// Vhost is the vhost file of domain.
func (l Layout) Vhost(domain string) string { return l.VhostDir() + "/" + domain + ".conf" }

// TuneConf is meow's global tuning file.
func (l Layout) TuneConf() string { return l.VhostDir() + "/00-lemp.conf" }

// Snippets is included by vhosts, not loaded on its own.
func (l Layout) Snippets() string { return l.VhostDir() + "/snippets" }

// PHPSnippetName is meow's PHP snippet (client_max_body_size and
// fastcgi_read_timeout), relative to VhostDir; PHP vhosts include it.
const PHPSnippetName = "snippets/meow-php.conf"

// PHPSnippet is the file of PHPSnippetName.
func (l Layout) PHPSnippet() string { return l.VhostDir() + "/" + PHPSnippetName }

// Htpasswd is the password file of kind (pma|panel).
func (l Layout) Htpasswd(kind string) string { return l.dir() + "/.htpasswd-" + kind }

// Distro is what Installer needs from the distro adapter.
type Distro interface {
	NginxRepo(ctx context.Context) error
	NginxFixLabels(ctx context.Context) error
	PkgInstall(ctx context.Context, desc string, pkgs ...string) error
	FirewallOpen(ctx context.Context) error
}

// Installer installs and checks nginx.
type Installer struct {
	D     Distro
	S     svc.Manager
	UI    *ui.UI
	State state.Store // sites root and, via State.Root, the path prefix for tests
}

// Test runs `nginx -t`, then repairs labels it may have created.
func (i Installer) Test(ctx context.Context) error {
	if err := i.UI.Run(ctx, "Testing the nginx configuration", sys.Cmd{Name: "nginx", Args: []string{"-t"}}); err != nil {
		return fmt.Errorf("nginx test: %w", err)
	}
	if err := i.D.NginxFixLabels(ctx); err != nil {
		return fmt.Errorf("nginx fix labels: %w", err)
	}
	return nil
}

// Install adds the repo, installs nginx, prepares the sites root, opens the
// firewall, tests the configuration and enables the service.
func (i Installer) Install(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	i.UI.Title("nginx")
	if err := i.D.NginxRepo(ctx); err != nil {
		return fmt.Errorf("nginx repo: %w", err)
	}
	if err := i.D.PkgInstall(ctx, "Installing nginx", "nginx"); err != nil {
		return fmt.Errorf("install nginx: %w", err)
	}
	if err := effects.New(i.UI).MkdirAll(filepath.Join(i.State.Root, i.State.SitesRoot()), 0o755); err != nil {
		return fmt.Errorf("create sites root: %w", err)
	}
	if err := i.D.FirewallOpen(ctx); err != nil {
		return fmt.Errorf("open firewall: %w", err)
	}
	if err := i.Test(ctx); err != nil {
		return err
	}
	if err := i.S.Enable(ctx, "nginx"); err != nil {
		return fmt.Errorf("enable nginx: %w", err)
	}
	return nil
}
