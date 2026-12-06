//lint:file-ignore ST1005 error texts are mandated verbatim by the bash oracle (init/modules/php.sh, phpcfg.sh)

package php

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"meow/internal/core/effects"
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
	fx := effects.New(i.UI)
	// In dry-run the repo was only previewed, so the package cannot be looked up yet.
	if !fx.DryRun() && !i.D.PkgExists(ctx, service) {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("check php %s availability: %w", ver, err)
		}
		in := i.D.Info()
		return fmt.Errorf("PHP %s is not available for %s %s.", ver, in.ID, in.Version)
	}
	if err := i.D.PHPInstall(ctx, ver); err != nil {
		return fmt.Errorf("install php %s: %w", ver, err)
	}
	if !fx.DryRun() { // the pool file only exists once the package is installed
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
	if err := fx.Run(ctx, "Testing the PHP-FPM configuration", sys.Cmd{Name: i.D.PHPFPMBin(ver), Args: []string{"-t"}}); err != nil {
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
