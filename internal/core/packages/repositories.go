package packages

import (
	"cmp"
	"context"
	"path/filepath"
	"slices"
	"strings"

	"meow/internal/core/advisories"
	"meow/internal/core/distro"
)

func (m Manager) architectures() string {
	switch m.Arch {
	case "arm64", "aarch64":
		return "aarch64,noarch"
	default:
		return "x86_64,noarch"
	}
}

func (m Manager) dnfQuery(ctx context.Context, mode string, patterns ...string) (string, error) {
	args := []string{"-q", "-C", "repoquery", mode, "--latest-limit=1", "--archlist=" + m.architectures(),
		"--qf", "%{name}\t%{evr}"}
	return m.run(ctx, "dnf", append(args, patterns...)...)
}

func (m Manager) available(ctx context.Context, version string) ([]Package, error) {
	prefix := distro.PHPPackagePrefix(m.Env.Family, version)
	if m.Env.Family == "rhel" {
		raw, err := m.dnfQuery(ctx, "--available", prefix+"*")
		rows := packageRows(raw, prefix)
		return slices.DeleteFunc(rows, func(p Package) bool { return !extensionPackage(p.Name, prefix) }), err
	}
	raw, err := m.run(ctx, "apt", "list", "--all-versions", prefix+"*")
	if err != nil {
		return nil, err
	}
	offered := map[string]map[string]bool{}
	for line := range strings.SplitSeq(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		name, sources, _ := strings.Cut(fields[0], "/")
		if sources == "now" || !extensionPackage(name, prefix) || !ValidName(name) {
			continue
		}
		if offered[name] == nil {
			offered[name] = map[string]bool{}
		}
		offered[name][fields[1]] = true
	}
	if len(offered) == 0 {
		return []Package{}, nil
	}
	names := make([]string, 0, len(offered))
	for name := range offered {
		names = append(names, name)
	}
	slices.Sort(names)
	policy, err := m.run(ctx, "apt-cache", append([]string{"policy"}, names...)...)
	if err != nil {
		return nil, err
	}
	result := map[string]Package{}
	var name string
	for line := range strings.SplitSeq(policy, "\n") {
		if header, ok := strings.CutSuffix(line, ":"); ok && offered[header] != nil {
			name = header
		}
		if candidate, ok := strings.CutPrefix(strings.TrimSpace(line), "Candidate: "); ok && offered[name][candidate] {
			result[name] = Package{Name: name, Version: candidate}
		}
	}
	return sortedPackages(result), nil
}

// Runtime and development packages share the extension package prefix.
func extensionPackage(name, prefix string) bool {
	suffix, ok := strings.CutPrefix(name, prefix)
	if !ok || suffix == "" {
		return false
	}
	switch suffix {
	case "cgi", "cli", "common", "dbg", "dev", "devel", "embedded", "fpm", "phpdbg", "litespeed", "zts":
		return false
	}
	return !strings.HasSuffix(suffix, "-dbgsym") && !strings.HasSuffix(suffix, "-debuginfo") &&
		!strings.HasSuffix(suffix, "-debugsource")
}

func (m Manager) installed(ctx context.Context) ([]Package, error) {
	if m.Env.Family == "rhel" {
		raw, err := m.run(ctx, "rpm", "-qa", "--qf", "%{NAME}\t%{EVR}\\n")
		return packageRows(raw, ""), err
	}
	raw, err := m.run(ctx, "dpkg-query", "-W", "-f=${db:Status-Status}\t${Package}\t${Version}\\n")
	out := map[string]Package{}
	for line := range strings.SplitSeq(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == "installed" && ValidName(fields[1]) {
			out[fields[1]] = Package{Name: fields[1], Version: fields[2]}
		}
	}
	return sortedPackages(out), err
}

func packageRows(raw, prefix string) []Package {
	out := map[string]Package{}
	for line := range strings.SplitSeq(raw, "\n") {
		name, version, ok := strings.Cut(line, "\t")
		if ok && ValidName(name) && strings.HasPrefix(name, prefix) && version != "" {
			out[name] = Package{Name: name, Version: version}
		}
	}
	return sortedPackages(out)
}

func sortedPackages(rows map[string]Package) []Package {
	out := make([]Package, 0, len(rows))
	for _, row := range rows {
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b Package) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func (m Manager) modules(ctx context.Context, name string) ([]string, error) {
	cmd, args := "dpkg-query", []string{"-L", "--", name}
	if m.Env.Family == "rhel" {
		cmd, args = "rpm", []string{"-ql", "--", name}
	}
	raw, err := m.run(ctx, cmd, args...)
	if err != nil {
		return nil, err
	}
	modules := []string{}
	for line := range strings.SplitSeq(raw, "\n") {
		base, sharedObject := strings.CutSuffix(filepath.Base(line), ".so")
		if sharedObject && (strings.Contains(line, "/php/") || strings.Contains(line, "/php-zts/")) && ValidName(base) {
			modules = append(modules, base)
		}
	}
	slices.Sort(modules)
	return slices.Compact(modules), nil
}

// lemp keeps the meow-managed packages of rows.
func (m Manager) lemp(rows []Update) []Update {
	out := []Update{}
	for _, u := range rows {
		if m.managed(u.Name) {
			out = append(out, u)
		}
	}
	return out
}

// upgradable lists every installed package with a newer candidate in the
// configured repositories, from the metadata already on the host.
func (m Manager) upgradable(ctx context.Context) ([]Update, error) {
	out := []Update{}
	if m.Env.Family == "rhel" {
		installed, err := m.installed(ctx)
		if err != nil {
			return nil, err
		}
		versions := make(map[string]string, len(installed))
		for _, p := range installed {
			versions[p.Name] = p.Version
		}
		raw, err := m.dnfQuery(ctx, "--upgrades")
		if err != nil {
			return nil, err
		}
		for _, p := range packageRows(raw, "") {
			if v := versions[p.Name]; v != "" && v != p.Version {
				out = append(out, Update{p.Name, v, p.Version})
			}
		}
		return out, nil
	}
	raw, err := m.run(ctx, "apt", "list", "--upgradable")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for line := range strings.SplitSeq(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[3] != "[upgradable" || fields[4] != "from:" {
			continue
		}
		name, _, _ := strings.Cut(fields[0], "/")
		if ValidName(name) && !seen[name] {
			seen[name] = true
			out = append(out, Update{name, strings.TrimSuffix(fields[5], "]"), fields[1]})
		}
	}
	return out, nil
}

func (m Manager) managed(name string) bool {
	if m.phpVersionOf(name) != "" {
		return true
	}
	name = strings.ToLower(name)
	if strings.HasPrefix(name, "nginx") || slices.Contains([]string{
		"certbot", "python3-certbot", "python3-certbot-nginx", "fail2ban", "fail2ban-server", "fail2ban-systemd",
		"ufw", "firewalld", "composer", "phpmyadmin", "jq",
	}, name) {
		return true
	}
	switch m.Env.DB.Engine {
	case "mariadb":
		return strings.HasPrefix(name, "mariadb-") || strings.HasPrefix(name, "libmariadb")
	case "mysql":
		return strings.HasPrefix(name, "mysql-") || strings.HasPrefix(name, "libmysqlclient")
	}
	return false
}

// coreInstalled returns installed versions of the core LEMP and OpenSSL
// packages for advisory matching.
func (m Manager) coreInstalled(ctx context.Context) ([]advisories.InstalledComponent, error) {
	pkgs, err := m.installed(ctx)
	if err != nil {
		return nil, err
	}

	type phpChoice struct {
		comp     advisories.InstalledComponent
		priority int
	}
	phpByBranch := make(map[string]phpChoice)
	var out []advisories.InstalledComponent

	for _, pkg := range pkgs {
		if m.Env != nil {
			if ver := m.phpVersionOf(pkg.Name); ver != "" {
				prio := phpPackagePriority(pkg.Name, m.Env.Family, ver)
				if existing, ok := phpByBranch[ver]; !ok || prio > existing.priority {
					phpByBranch[ver] = phpChoice{
						comp: advisories.InstalledComponent{
							Component: "php",
							Package:   pkg.Name,
							Version:   pkg.Version,
							Branch:    ver,
						},
						priority: prio,
					}
				}
				continue
			}
		}

		var comp string
		switch {
		case pkg.Name == "nginx" || pkg.Name == "nginx-core" || pkg.Name == "nginx-full" || pkg.Name == "nginx-light":
			comp = "nginx"
		case strings.EqualFold(pkg.Name, "mariadb-server"):
			comp = "mariadb"
		case pkg.Name == "mysql-server" || pkg.Name == "mysql-community-server":
			comp = "mysql"
		case pkg.Name == "redis-server" || pkg.Name == "redis":
			comp = "redis"
		case pkg.Name == "openssl" || pkg.Name == "libssl3" || pkg.Name == "libssl3t64" || pkg.Name == "openssl-libs":
			comp = "openssl"
		}
		if comp != "" {
			out = append(out, advisories.InstalledComponent{
				Component: comp,
				Package:   pkg.Name,
				Version:   pkg.Version,
			})
		}
	}

	for _, choice := range phpByBranch {
		out = append(out, choice.comp)
	}

	slices.SortFunc(out, func(a, b advisories.InstalledComponent) int {
		if c := cmp.Compare(a.Component, b.Component); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Branch, b.Branch); c != 0 {
			return c
		}
		return cmp.Compare(a.Package, b.Package)
	})
	return out, nil
}

func phpPackagePriority(pkgName, family, ver string) int {
	prefix := distro.PHPPackagePrefix(family, ver)
	switch pkgName {
	case prefix + "fpm":
		return 3
	case prefix + "cli":
		return 2
	case prefix + "common":
		return 1
	default:
		return 0
	}
}
