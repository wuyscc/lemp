package packages

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"meow/internal/core/distro"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// Scope selects which packages a package upgrade applies.
type Scope string

const (
	// ScopeLEMP upgrades only the pending meow-managed packages: nginx, the
	// database server, PHP and the tools meow installs.
	ScopeLEMP Scope = "lemp"
	// ScopeSystem upgrades every installed package, like apt-get upgrade.
	ScopeSystem Scope = "system"
)

// ParseScope accepts "lemp" and "system".
func ParseScope(s string) (Scope, error) {
	switch Scope(s) {
	case ScopeLEMP, ScopeSystem:
		return Scope(s), nil
	}
	return "", fmt.Errorf("unknown package upgrade scope %q: expected lemp or system", s)
}

// Cached reports the last package check for scope without running anything.
func (m Manager) Cached(scope Scope) (Status, error) {
	if scope == ScopeSystem {
		return m.SystemStatus()
	}
	return m.Status()
}

// Check refreshes the package check when it is stale (or always, with force)
// and reports it for scope.
func (m Manager) Check(ctx context.Context, scope Scope, force bool) (Status, error) {
	if scope == ScopeSystem {
		return m.RefreshSystem(ctx, force)
	}
	return m.Refresh(ctx, force)
}

// SystemUpdates lists every upgradable installed package from the repository
// metadata already on the host; it does not refresh that metadata.
func (m Manager) SystemUpdates(ctx context.Context) ([]Update, error) {
	return m.upgradable(ctx)
}

// Pending refreshes repository metadata and lists the upgrades scope applies.
func (m Manager) Pending(ctx context.Context, scope Scope) ([]Update, error) {
	if err := m.refreshMetadata(ctx); err != nil {
		return nil, err
	}
	all, err := m.upgradable(ctx)
	if err != nil {
		return nil, fmt.Errorf("could not read package candidates: %w", err)
	}
	if scope == ScopeSystem {
		return all, nil
	}
	return m.lemp(all), nil
}

// UpgradeCmd is the command that upgrades pending in scope. The LEMP scope
// names each package and only upgrades ones already installed; the system
// scope upgrades everything. Neither removes packages: apt gets --no-remove
// and keeps changed config files, dnf ignores obsoletes, which would replace
// (remove) an installed package.
func (m Manager) UpgradeCmd(scope Scope, pending []Update) sys.Cmd {
	names := upgradeNames(pending)
	if m.Env.Family == "rhel" {
		args := []string{"upgrade", "-y", "--setopt=obsoletes=0"}
		if scope != ScopeSystem {
			args = append(args, names...)
		}
		return sys.Cmd{Name: "dnf", Args: args}
	}
	args := []string{"DEBIAN_FRONTEND=noninteractive", "apt-get", "-o", distro.AptLockTimeout}
	if scope == ScopeSystem {
		args = append(args, "upgrade")
	} else {
		args = append(args, "install", "--only-upgrade")
	}
	args = append(args, "-y", "--no-remove", "-o", "Dpkg::Options::=--force-confold")
	if scope != ScopeSystem {
		args = append(args, names...)
	}
	return sys.Cmd{Name: "env", Args: args}
}

// upgradeNames keeps the valid package names of pending.
func upgradeNames(pending []Update) []string {
	names := make([]string, 0, len(pending))
	for _, u := range pending {
		if ValidName(u.Name) {
			names = append(names, u.Name)
		}
	}
	return names
}

// Upgrade runs UpgradeCmd for pending through out and returns the packages it
// upgraded. The LEMP scope upgrades only validly named packages, and does
// nothing when none is left: a command without names would upgrade the whole
// system. It never restarts services: the caller does that once the package
// manager has finished.
func (m Manager) Upgrade(ctx context.Context, out *ui.UI, scope Scope, pending []Update) ([]Update, error) {
	if scope != ScopeSystem {
		pending = slices.DeleteFunc(slices.Clone(pending), func(u Update) bool { return !ValidName(u.Name) })
	}
	if len(pending) == 0 {
		return nil, nil
	}
	desc := fmt.Sprintf("Upgrading %d LEMP package(s)", len(pending))
	if scope == ScopeSystem {
		desc = fmt.Sprintf("Upgrading %d system package(s)", len(pending))
	}
	if err := out.RunWithDiagnostics(ctx, desc, m.UpgradeCmd(scope, pending)); err != nil {
		return nil, err
	}
	return pending, nil
}

// Affected names the stack services whose packages are in rows.
type Affected struct {
	Nginx bool
	DB    bool
	PHP   []string // PHP versions, e.g. "8.3"
}

// Any reports whether a service needs a restart or reload.
func (a Affected) Any() bool { return a.Nginx || a.DB || len(a.PHP) > 0 }

// Affected maps upgraded packages to the services that run them.
func (m Manager) Affected(rows []Update) Affected {
	var a Affected
	for _, u := range rows {
		name := strings.ToLower(u.Name)
		if strings.HasPrefix(name, "nginx") {
			a.Nginx = true
		}
		switch m.Env.DB.Engine {
		case "mariadb":
			a.DB = a.DB || strings.HasPrefix(name, "mariadb-")
		case "mysql":
			a.DB = a.DB || strings.HasPrefix(name, "mysql-")
		}
		if ver := m.phpVersionOf(u.Name); ver != "" && !slices.Contains(a.PHP, ver) {
			a.PHP = append(a.PHP, ver)
		}
	}
	return a
}

// phpVersionOf returns the installed PHP version whose packages include name.
func (m Manager) phpVersionOf(name string) string {
	for _, p := range m.Env.PHP {
		prefix := distro.PHPPackagePrefix(m.Env.Family, p.Ver)
		if m.Env.Family == "rhel" {
			prefix = strings.TrimSuffix(prefix, "php-")
			if name == strings.TrimSuffix(prefix, "-") {
				return p.Ver
			}
		}
		if strings.HasPrefix(name, prefix) {
			return p.Ver
		}
	}
	return ""
}
