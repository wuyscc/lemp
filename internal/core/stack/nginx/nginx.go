// Package nginx installs nginx from nginx.org and owns its on-disk layout
// (port of init/modules/nginx.sh): the same layout on every distro family.
package nginx

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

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

// DefaultVhost is meow's catch-all fallback vhost for undefined domains.
func (l Layout) DefaultVhost() string { return l.VhostDir() + "/00-default.conf" }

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
	NginxRepo(ctx context.Context, track string) error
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
	Track string      // "stable" (or "") or "mainline"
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

// HasIPv6 reports whether the host has IPv6 configured. On Linux it checks
// /proc/net/if_inet6; on other OSes (e.g. macOS dev/test hosts) it returns true.
func HasIPv6() bool {
	if runtime.GOOS != "linux" {
		return true
	}
	b, err := os.ReadFile("/proc/net/if_inet6")
	return err == nil && len(strings.TrimSpace(string(b))) > 0
}

// DefaultVhostConf returns the catch-all fallback vhost configuration.
func DefaultVhostConf(ipv6 bool) string {
	v6HTTP := ""
	v6HTTPS := ""
	if ipv6 {
		v6HTTP = "    listen [::]:80 default_server;\n"
		v6HTTPS = "    listen [::]:443 ssl default_server;\n"
	}
	return "# Fallback for requests that do not match any configured site.\n" +
		"server {\n" +
		"    listen 80 default_server;\n" +
		v6HTTP +
		"    server_name _;\n" +
		"    return 444;\n" +
		"}\n\n" +
		"server {\n" +
		"    listen 443 ssl default_server;\n" +
		v6HTTPS +
		"    server_name _;\n" +
		"    ssl_reject_handshake on;\n" +
		"}\n"
}

// Install adds the repo, installs nginx, replaces the stock default vhost
// with a catch-all fallback, prepares the sites root, opens the firewall,
// tests the configuration and enables the service.
func (i Installer) Install(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	i.UI.Title("nginx")
	if err := i.D.NginxRepo(ctx, i.Track); err != nil {
		return fmt.Errorf("nginx repo: %w", err)
	}
	if err := i.D.PkgInstall(ctx, "Installing nginx", "nginx"); err != nil {
		return fmt.Errorf("install nginx: %w", err)
	}
	l := At(i.State.Root)
	if !i.UI.DryRun() {
		if err := os.Remove(l.Vhost("default")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove stock default vhost: %w", err)
		}
	}
	if err := i.UI.WriteFile(l.DefaultVhost(), []byte(DefaultVhostConf(HasIPv6())), 0o644); err != nil {
		return fmt.Errorf("write default vhost: %w", err)
	}
	if err := i.UI.MkdirAll(filepath.Join(i.State.Root, i.State.SitesRoot()), 0o755); err != nil {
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
