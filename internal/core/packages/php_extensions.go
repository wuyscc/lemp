package packages

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"meow/internal/core/distro"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

var packageName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.+_-]{0,191}$`)

func ValidName(name string) bool { return packageName.MatchString(name) }

// PHPExtensions applies one installed PHP version's package naming and
// protection rules to both catalog reads and exact package changes.
type PHPExtensions struct {
	manager  Manager
	version  string
	required []string
}

func (m Manager) PHPExtensions(version string, required []string) PHPExtensions {
	return PHPExtensions{manager: m, version: version, required: required}
}

// Catalog combines cached repository candidates with the live inventory.
func (p PHPExtensions) Catalog(ctx context.Context) (Catalog, error) {
	cached, _ := p.manager.read()
	available, ok := cached.Catalogs[p.version]
	out := Catalog{Available: available, Stale: cached.Stale || !ok}
	if !ok {
		var err error
		out.Available, err = p.manager.available(ctx, p.version)
		if err != nil {
			out.Available = []Package{}
			out.Error = "Could not read repository packages."
		}
	}
	installed, err := p.installed(ctx)
	out.Installed = installed
	return out, err
}

// CheckInstall confirms the exact name against current repository metadata.
func (p PHPExtensions) CheckInstall(ctx context.Context, name string) error {
	available, err := p.manager.available(ctx, p.version)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(available, func(pkg Package) bool { return pkg.Name == name }) {
		return fmt.Errorf("%s is not offered for PHP %s by the configured repositories", name, p.version)
	}
	return nil
}

// Remove checks the live inventory and removes only the selected package.
func (p PHPExtensions) Remove(ctx context.Context, name string, out *ui.UI, dryRun bool) error {
	inventory, err := p.installed(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(inventory, func(pkg Package) bool { return pkg.Name == name && pkg.Removable }) {
		return fmt.Errorf("%s is not a confirmed optional PHP %s package", name, p.version)
	}
	if !dryRun {
		if err := p.confirmRemoval(ctx, name); err != nil {
			return fmt.Errorf("cannot remove %s safely: %w", name, err)
		}
	}
	cmd := sys.Cmd{Name: "dpkg", Args: []string{"--remove", "--", name}}
	if p.manager.Env.Family == "rhel" {
		cmd = sys.Cmd{Name: "rpm", Args: []string{"-e", "--", name}}
	}
	return out.Run(ctx, "Removing "+name, cmd)
}

func (p PHPExtensions) installed(ctx context.Context) ([]Package, error) {
	installed, err := p.manager.installed(ctx)
	if err != nil {
		return nil, err
	}
	out := []Package{}
	prefix := distro.PHPPackagePrefix(p.manager.Env.Family, p.version)
	for _, pkg := range installed {
		if !strings.HasPrefix(pkg.Name, prefix) {
			continue
		}
		pkg.Modules, _ = p.manager.modules(ctx, pkg.Name)
		pkg.Removable = len(pkg.Modules) > 0 && !slices.Contains(p.required, pkg.Name) &&
			pkg.Name != prefix+"opcache"
		out = append(out, pkg)
	}
	return out, ctx.Err()
}

// The native erase also refuses to remove packages with reverse dependencies.
func (p PHPExtensions) confirmRemoval(ctx context.Context, name string) error {
	if p.manager.Env.Family == "rhel" {
		_, err := p.manager.run(ctx, "rpm", "-e", "--test", "--", name)
		return err
	}
	raw, err := p.manager.run(ctx, "apt-get", "-o", distro.AptLockTimeout, "-s", "remove", "--", name)
	if err != nil {
		return err
	}
	removed := false
	for line := range strings.SplitSeq(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "Inst", "Conf", "Purg":
			return errors.New("removal would change other packages")
		case "Remv":
			pkg, _, _ := strings.Cut(fields[1], ":")
			if pkg != name {
				return fmt.Errorf("removal also requires removing %s", pkg)
			}
			removed = true
		}
	}
	if !removed {
		return errors.New("package manager did not confirm the removal")
	}
	return nil
}
