// Package distro abstracts the per-family package, repo and path differences
// (port of init/distro/*.sh). New picks the implementation by Info.Family.
package distro

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"meow/internal/core/effects"
	"meow/internal/core/osinfo"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// Distro is the full contract the debian and rhel adapters implement
// (init/distro/debian.sh and rhel.sh). Consumers do not depend on it: each
// defines the few methods it uses (php.Distro, db.Distro, txn.Distro, ...).
// PHP versions are written "8.3".
type Distro interface {
	Info() osinfo.Info

	// packages
	PkgInstall(ctx context.Context, desc string, pkgs ...string) error
	PkgRefresh(ctx context.Context) error // warn-only on failure for Debian (bash parity); error on EL
	PkgExists(ctx context.Context, pkg string) bool
	PkgInstalled(ctx context.Context, pattern string) bool
	Base(ctx context.Context) error

	// nginx
	NginxRepo(ctx context.Context) error
	NginxFixLabels(ctx context.Context) error

	// php
	PHPRepo(ctx context.Context) error
	PHPInstall(ctx context.Context, ver string) error
	PHPPost(ctx context.Context, ver string) error
	PHPFPMService(ver string) string
	PHPFPMBin(ver string) string
	PHPPoolFile(ver string) string
	PHPIniDir(ver string) string
	PHPSock(ver string) string
	PHPCLI(ver string) string

	// databases
	MariaDBRepo(ctx context.Context, ver string) error
	MariaDBInstall(ctx context.Context) error
	MySQLRepo(ctx context.Context, ver string) error
	MySQLInstall(ctx context.Context) error
	MySQLService() string
	MySQLRoot(ctx context.Context) (newPassword string, err error) // EL: sets and returns a new root password; Debian: "", nil
	DBConfFile(engine string) string
	DBConfInclude(ctx context.Context, cnf string) error

	// system
	SELinux(ctx context.Context, sitesRoot string) error
	SELinuxPath(ctx context.Context, dir, typ string) error // typ "" = httpd_sys_rw_content_t
	SELinuxProxy(ctx context.Context) error
	FirewallOpen(ctx context.Context) error
	CertbotInstall(ctx context.Context) error
	CertbotTimer() string

	// repo probing: URLs only, HTTP lives in package versions
	RepoProbeURL(product, version string) string // mariadb|mysql|php; php returns "" on Debian (see PHPIndexURL)
	PHPIndexURL() string                         // Debian family: the Packages.gz index of Sury/ondrej; EL: ""
}

// Options configures New. Root prefixes every file the Go code writes
// (apt sources, keyrings, preferences); command paths stay unprefixed.
// Runner and UI are required for every method that runs commands or writes
// files; Rand is the entropy source for generated secrets (nil = crypto/rand).
type Options struct {
	Info   osinfo.Info
	Root   string
	Runner sys.Runner
	UI     *ui.UI
	Rand   io.Reader
}

// New returns the Distro for o.Info.Family.
func New(o Options) (Distro, error) {
	switch o.Info.Family {
	case "debian":
		return &debian{o: o}, nil
	case "rhel":
		return &rhel{o: o}, nil
	}
	return nil, fmt.Errorf("unsupported distro family %q", o.Info.Family)
}

// path maps an absolute system path under Root.
func (o Options) path(p string) string { return filepath.Join(o.Root, p) }

// fx returns the effects module acting through o.UI.
func (o Options) fx() *effects.Effects { return effects.New(o.UI) }

// writeFile writes data to p (under Root) atomically, creating parents.
// It does nothing in dry-run.
func (o Options) writeFile(p string, data []byte, mode os.FileMode) error {
	return o.fx().WriteFile(o.path(p), data, mode)
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// fetchTmp downloads url into a fresh temp file next to dest (a system path)
// and returns the temp path; "" in dry-run (see effects.FetchTmp).
func (o Options) fetchTmp(ctx context.Context, desc, url, dest string) (string, error) {
	return o.fx().FetchTmp(ctx, desc, url, o.path(dest))
}

// download fetches url to dest atomically.
func (o Options) download(ctx context.Context, desc, url, dest string) error {
	return o.fx().Download(ctx, desc, url, o.path(dest))
}
