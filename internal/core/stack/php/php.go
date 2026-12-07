//lint:file-ignore ST1005 error texts are mandated verbatim by the bash oracle (init/modules/php.sh, phpcfg.sh)

package php

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"meow/internal/core/fsx"
	"meow/internal/core/osinfo"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

var versionRe = regexp.MustCompile(`^[0-9]\.[0-9]+$`)

// ValidVersion reports whether v looks like "8.3".
func ValidVersion(v string) bool { return versionRe.MatchString(v) }

// Pool edits: line-wise equivalents of the bash sed -E script. Remi enables an
// ACL that overrides listen.owner, so it is commented out.
var poolEdits = []struct {
	re   *regexp.Regexp
	repl string
}{
	{regexp.MustCompile(`^;?\s*user\s*=.*`), "user = " + nginx.WebUser},
	{regexp.MustCompile(`^;?\s*group\s*=.*`), "group = " + nginx.WebUser},
	{regexp.MustCompile(`^;?\s*listen\.owner\s*=.*`), "listen.owner = " + nginx.WebUser},
	{regexp.MustCompile(`^;?\s*listen\.group\s*=.*`), "listen.group = " + nginx.WebUser},
	{regexp.MustCompile(`^(listen\.acl_(users|groups)\s*=.*)`), ";$1"},
}

// Distro is what Installer needs from the distro adapter.
type Distro interface {
	Info() osinfo.Info
	PkgExists(ctx context.Context, pkg string) bool
	PHPRepo(ctx context.Context) error
	PHPInstall(ctx context.Context, ver string) error
	PHPPost(ctx context.Context, ver string) error
	PHPFPMService(ver string) string
	PHPFPMBin(ver string) string
	PHPPoolFile(ver string) string
}

// Installer installs one PHP-FPM version.
type Installer struct {
	D    Distro
	S    svc.Manager
	UI   *ui.UI
	Ini  Ini
	Root string
}

// Install adds the repo, installs PHP and PHP-FPM, points the pool at nginx,
// writes the install ini layer, tests the configuration and (re)starts FPM.
func (i Installer) Install(ctx context.Context, ver string) error {
	if !versionRe.MatchString(ver) {
		return fmt.Errorf("Bad PHP version: %s (expected like 8.3)", ver)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	i.UI.Title("PHP " + ver)
	if err := i.D.PHPRepo(ctx); err != nil {
		return fmt.Errorf("php repo: %w", err)
	}
	service := i.D.PHPFPMService(ver)
	// In dry-run the repo was only previewed, so the package cannot be looked up yet.
	if !i.UI.DryRun() && !i.D.PkgExists(ctx, service) {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("check php %s availability: %w", ver, err)
		}
		in := i.D.Info()
		return fmt.Errorf("PHP %s is not available for %s %s.", ver, in.ID, in.Version)
	}
	if err := i.D.PHPInstall(ctx, ver); err != nil {
		return fmt.Errorf("install php %s: %w", ver, err)
	}
	if !i.UI.DryRun() { // the pool file only exists once the package is installed
		if err := i.editPool(filepath.Join(i.Root, i.D.PHPPoolFile(ver))); err != nil {
			return fmt.Errorf("edit php-fpm pool: %w", err)
		}
		if err := i.Ini.WriteInstall(ver); err != nil {
			return err
		}
	}
	if err := i.D.PHPPost(ctx, ver); err != nil {
		return fmt.Errorf("php post-install: %w", err)
	}
	if err := i.UI.Run(ctx, "Testing the PHP-FPM configuration", sys.Cmd{Name: i.D.PHPFPMBin(ver), Args: []string{"-t"}}); err != nil {
		return fmt.Errorf("php-fpm test: %w", err)
	}
	if err := i.S.Enable(ctx, service); err != nil {
		return fmt.Errorf("enable %s: %w", service, err)
	}
	if err := i.S.Restart(ctx, service); err != nil {
		return fmt.Errorf("restart %s: %w", service, err)
	}
	return nil
}

// editPool backs the pool up once (.orig) and applies poolEdits.
func (i Installer) editPool(pool string) error {
	b, err := os.ReadFile(pool)
	if err != nil {
		return err
	}
	st, err := os.Stat(pool)
	if err != nil {
		return err
	}
	if _, err := os.Stat(pool + ".orig"); os.IsNotExist(err) {
		if err := fsx.WriteFile(pool+".orig", b, st.Mode().Perm()); err != nil {
			return fmt.Errorf("backup %s: %w", pool, err)
		}
	} else if err != nil {
		return err
	}
	return fsx.WriteFile(pool, []byte(editPoolText(string(b))), st.Mode().Perm())
}

func editPoolText(s string) string {
	ls := strings.Split(s, "\n")
	for n, l := range ls {
		for _, e := range poolEdits {
			l = e.re.ReplaceAllString(l, e.repl)
		}
		ls[n] = l
	}
	return strings.Join(ls, "\n")
}

type pkgRemover interface {
	PkgRemove(ctx context.Context, desc string, pkgs ...string) error
}

type pkgInstaller interface {
	PkgInstall(ctx context.Context, desc string, pkgs ...string) error
}

type extResolver interface {
	PHPExtPkg(ctx context.Context, ver, ext string) (string, error)
}

type cliProvider interface {
	PHPCLI(ver string) string
}

// Remove disables/stops the PHP-FPM service and removes the PHP-FPM package.
func (i Installer) Remove(ctx context.Context, ver string) error {
	if !versionRe.MatchString(ver) {
		return fmt.Errorf("Bad PHP version: %s (expected like 8.3)", ver)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	pr, ok := i.D.(pkgRemover)
	if !ok {
		return fmt.Errorf("distro %T does not support package removal", i.D)
	}
	service := i.D.PHPFPMService(ver)
	if err := i.UI.Run(ctx, "Disabling and stopping "+service, sys.Cmd{Name: "systemctl", Args: []string{"disable", "--now", service}}); err != nil {
		return fmt.Errorf("disable %s: %w", service, err)
	}
	if err := pr.PkgRemove(ctx, "Removing PHP "+ver+" FPM", service); err != nil {
		return fmt.Errorf("remove php %s: %w", ver, err)
	}
	return nil
}

// ListExt returns a sorted unique list of loaded PHP modules for ver.
func (i Installer) ListExt(ctx context.Context, ver string) ([]string, error) {
	if !versionRe.MatchString(ver) {
		return nil, fmt.Errorf("Bad PHP version: %s (expected like 8.3)", ver)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cp, ok := i.D.(cliProvider)
	if !ok {
		return nil, fmt.Errorf("distro %T does not support PHP CLI lookup", i.D)
	}
	res, err := i.S.Runner.Run(ctx, sys.Cmd{Name: cp.PHPCLI(ver), Args: []string{"-m"}})
	if err != nil {
		return nil, fmt.Errorf("list php %s extensions: %w", ver, err)
	}
	return parsePHPModules(string(res.Stdout)), nil
}

func parsePHPModules(out string) []string {
	seen := map[string]bool{}
	inPHP := false
	for _, line := range strings.Split(out, "\n") {
		s := strings.TrimSpace(line)
		if s == "" {
			continue
		}
		if strings.HasPrefix(s, "[") {
			inPHP = s == "[PHP Modules]"
			continue
		}
		if inPHP {
			seen[s] = true
		}
	}
	mods := make([]string, 0, len(seen))
	for m := range seen {
		mods = append(mods, m)
	}
	sort.Strings(mods)
	return mods
}

func resolveExtPkgs(ctx context.Context, r extResolver, ver string, exts []string) ([]string, error) {
	if len(exts) == 0 {
		return nil, fmt.Errorf("no extensions specified")
	}
	seen := make(map[string]bool, len(exts))
	pkgs := make([]string, 0, len(exts))
	for _, ext := range exts {
		pkg, err := r.PHPExtPkg(ctx, ver, ext)
		if err != nil {
			return nil, err
		}
		if !seen[pkg] {
			seen[pkg] = true
			pkgs = append(pkgs, pkg)
		}
	}
	return pkgs, nil
}

// AddExt resolves, installs, and enables PHP extensions for ver, then restarts PHP-FPM.
func (i Installer) AddExt(ctx context.Context, ver string, exts []string) error {
	if !versionRe.MatchString(ver) {
		return fmt.Errorf("Bad PHP version: %s (expected like 8.3)", ver)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	er, ok := i.D.(extResolver)
	pi, ok2 := i.D.(pkgInstaller)
	if !ok || !ok2 {
		return fmt.Errorf("distro %T does not support extension installation", i.D)
	}
	pkgs, err := resolveExtPkgs(ctx, er, ver, exts)
	if err != nil {
		return err
	}
	if err := pi.PkgInstall(ctx, fmt.Sprintf("Installing PHP %s extensions (%s)", ver, strings.Join(exts, ", ")), pkgs...); err != nil {
		return fmt.Errorf("install php %s extensions: %w", ver, err)
	}
	service := i.D.PHPFPMService(ver)
	if err := i.S.Restart(ctx, service); err != nil {
		return fmt.Errorf("restart %s: %w", service, err)
	}
	return nil
}

// RemoveExt resolves and removes PHP extensions for ver, then restarts PHP-FPM.
func (i Installer) RemoveExt(ctx context.Context, ver string, exts []string) error {
	if !versionRe.MatchString(ver) {
		return fmt.Errorf("Bad PHP version: %s (expected like 8.3)", ver)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	er, ok := i.D.(extResolver)
	pr, ok2 := i.D.(pkgRemover)
	if !ok || !ok2 {
		return fmt.Errorf("distro %T does not support extension removal", i.D)
	}
	pkgs, err := resolveExtPkgs(ctx, er, ver, exts)
	if err != nil {
		return err
	}
	if err := pr.PkgRemove(ctx, fmt.Sprintf("Removing PHP %s extensions (%s)", ver, strings.Join(exts, ", ")), pkgs...); err != nil {
		return fmt.Errorf("remove php %s extensions: %w", ver, err)
	}
	service := i.D.PHPFPMService(ver)
	if err := i.S.Restart(ctx, service); err != nil {
		return fmt.Errorf("restart %s: %w", service, err)
	}
	return nil
}
