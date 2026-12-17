package packages

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"meow/internal/core/advisories"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func seedEmptyAdvisories(t *testing.T, root string) {
	t.Helper()
	p := filepath.Join(root, "var", "cache", "meow-lemp", "advisories.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"schema_version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAPTRefreshKeepsLastSuccessAndDiscoversModules(t *testing.T) {
	ctx := context.Background()
	runner := sys.NewFake()
	root := t.TempDir()
	seedEmptyAdvisories(t, root)
	m := Manager{Root: root, Runner: runner, Env: &state.Env{
		Family: "debian", DB: state.DB{Engine: "mariadb"}, PHP: []state.PHP{{Ver: "8.3"}, {Ver: "8.4"}},
	}}
	const refresh = "apt-get -o DPkg::Lock::Timeout=300 -o APT::Update::Error-Mode=any -qq update"
	on := func(line, out string) { runner.On(line, sys.Result{Stdout: []byte(out)}, nil) }
	on("apt list --upgradable", `Listing...
mariadb-server/stable 11.8.2 arm64 [upgradable from: 11.8.1]
php8.4-amqp/stable 2.2.1 arm64 [upgradable from: 2.2.0]
python3-certbot-nginx/stable 4.1 all [upgradable from: 4.0]
bash/stable 5.1 arm64 [upgradable from: 5.0]
php8.2-fpm/stable 8.2.3 arm64 [upgradable from: 8.2.2]
`)
	on("apt list --all-versions php8.3-*", "php8.3-rdkafka/stable 6.0 arm64\nphp8.3-missing/now 1.0 arm64 [installed,local]\n")
	on("apt list --all-versions php8.4-*", "php8.4-amqp/testing 2.2.2 arm64\nphp8.4-amqp/stable 2.2.1 arm64\nphp8.4-pgsql/stable 8.4.15 arm64\n")
	on("apt-cache policy php8.3-rdkafka", "php8.3-rdkafka:\n  Candidate: 6.0\n")
	on("apt-cache policy php8.4-amqp php8.4-pgsql", "php8.4-amqp:\n  Candidate: 2.2.1\nphp8.4-pgsql:\n  Candidate: 8.4.15\n")
	on("dpkg-query -W -f=${db:Status-Status}\t${Package}\t${Version}\\n",
		"installed\tphp8.4-pgsql\t8.4.15\ninstalled\tphp8.4-opcache\t8.4.15\nconfig-files\tphp8.4-gd\t8.4.15\n")
	on("dpkg-query -L -- php8.4-pgsql", "/usr/lib/php/20240924/pdo_pgsql.so\n/usr/lib/php/20240924/pgsql.so\n")
	on("dpkg-query -L -- php8.4-opcache", "/usr/lib/php/20240924/opcache.so\n")
	status, err := m.Refresh(ctx, true)
	if err != nil || status.Error != "" || status.Stale || len(status.Updates) != 3 {
		t.Fatalf("check = %+v, %v", status, err)
	}
	for _, line := range runner.Lines() {
		if strings.Contains(line, " install ") || strings.Contains(line, " upgrade ") || strings.Contains(line, "systemctl") {
			t.Fatalf("check changed system state: %s", line)
		}
	}
	extensions := m.PHPExtensions("8.4", nil)
	catalog, err := extensions.Catalog(ctx)
	if err != nil || len(catalog.Available) != 2 || len(catalog.Installed) != 2 {
		t.Fatalf("catalog = %+v, %v", catalog, err)
	}
	if catalog.Available[0].Version != "2.2.1" || catalog.Installed[0].Removable || !catalog.Installed[1].Removable ||
		!reflect.DeepEqual(catalog.Installed[1].Modules, []string{"pdo_pgsql", "pgsql"}) {
		t.Fatalf("incorrect package ownership or removal protection: %+v", catalog.Installed)
	}
	old, err := m.PHPExtensions("8.3", nil).Catalog(ctx)
	if err != nil || len(old.Available) != 1 || old.Available[0].Name != "php8.3-rdkafka" {
		t.Fatalf("8.3 catalog = %+v, %v", old, err)
	}
	runner.On(refresh, sys.Result{}, errors.New("repository unavailable"))
	failed, err := m.Refresh(ctx, true)
	if err != nil || !failed.Stale || failed.Error == "" || !failed.CheckedAt.Equal(status.CheckedAt) ||
		!reflect.DeepEqual(failed.Updates, status.Updates) {
		t.Fatalf("failed check = %+v, %v", failed, err)
	}
	catalog, err = extensions.Catalog(ctx)
	if err != nil || !catalog.Stale || len(catalog.Available) != 2 {
		t.Fatalf("cached catalog = %+v, %v", catalog, err)
	}
	on("apt-get -o DPkg::Lock::Timeout=300 -s remove -- php8.4-pgsql", "Remv php8.4-pgsql [8.4.15]\nRemv php8.4-fpm [8.4.15]\n")
	u := ui.New(ui.Options{Out: io.Discard, Err: io.Discard, Runner: runner})
	if err := extensions.Remove(ctx, "php8.4-pgsql", u, false); err == nil {
		t.Fatal("removal would also remove PHP-FPM")
	}
}

func TestDNFMatchesExactVariantsAndReportsManagedCandidates(t *testing.T) {
	ctx := context.Background()
	runner := sys.NewFake()
	root := t.TempDir()
	seedEmptyAdvisories(t, root)
	m := Manager{Root: root, Runner: runner, Arch: "aarch64", Env: &state.Env{
		Family: "rhel", DB: state.DB{Engine: "mysql"}, PHP: []state.PHP{{Ver: "8.4"}, {Ver: "8.5"}},
	}}
	on := func(line, out string) { runner.On(line, sys.Result{Stdout: []byte(out)}, nil) }
	const query = " --latest-limit=1 --archlist=aarch64,noarch --qf %{name}\t%{evr}"
	on("dnf -q -C repoquery --available"+query+" php84-php-*", "php84-php-pecl-redis5\t5.0-1\nphp84-php-pecl-redis6\t6.0-1\n")
	on("dnf -q -C repoquery --available"+query+" php85-php-*", "php85-php-pecl-rdkafka\t6.0-2\n")
	on("dnf -q -C repoquery --upgrades"+query, "mysql-community-server\t8.4.7-1\nnginx\t1.28.1-1\nphp84-php-pecl-redis5\t5.0-1\n")
	on("rpm -qa --qf %{NAME}\t%{EVR}\\n", "mysql-community-server\t8.4.6-1\nnginx\t1.28.0-1\nphp84-php-pecl-redis5\t4.9-1\n")
	on("rpm -ql -- php84-php-pecl-redis5", "/opt/remi/php84/root/usr/lib64/php/modules/redis.so\n")
	if status, err := m.Refresh(ctx, true); err != nil || status.Stale || len(status.Updates) != 3 {
		t.Fatalf("check = %+v, %v", status, err)
	}
	extensions := m.PHPExtensions("8.4", nil)
	catalog, err := extensions.Catalog(ctx)
	if err != nil || len(catalog.Available) != 2 || len(catalog.Installed) != 1 ||
		catalog.Available[0].Name != "php84-php-pecl-redis5" || catalog.Available[1].Name != "php84-php-pecl-redis6" ||
		!catalog.Installed[0].Removable {
		t.Fatalf("catalog = %+v, %v", catalog, err)
	}
	const check = "rpm -e --test -- php84-php-pecl-redis5"
	const erase = "rpm -e -- php84-php-pecl-redis5"
	u := ui.New(ui.Options{Out: io.Discard, Err: io.Discard, Runner: runner})
	runner.On(check, sys.Result{}, errors.New("failed dependencies"))
	if err := extensions.Remove(ctx, "php84-php-pecl-redis5", u, false); err == nil {
		t.Fatal("removal ignored RPM dependency protection")
	}
	for _, line := range runner.Lines() {
		if line == erase {
			t.Fatal("attempted erase after dependency failure")
		}
	}
	on(check, "")
	if err := extensions.Remove(ctx, "php84-php-pecl-redis5", u, false); err != nil {
		t.Fatal(err)
	}
	lines := runner.Lines()
	if len(lines) < 2 || lines[len(lines)-2] != check || lines[len(lines)-1] != erase {
		t.Fatalf("removal ran %v, want commands ending in %s and %s", lines, check, erase)
	}
}

func TestSystemUpdatesListEveryUpgradablePackage(t *testing.T) {
	ctx := context.Background()
	t.Run("apt", func(t *testing.T) {
		runner := sys.NewFake()
		root := t.TempDir()
		seedEmptyAdvisories(t, root)
		m := Manager{Root: root, Runner: runner, Env: &state.Env{Family: "debian", DB: state.DB{Engine: "mariadb"}}}
		if s, err := m.SystemStatus(); err != nil || !s.Stale || s.Updates == nil {
			t.Fatalf("empty cache = %+v, %v; want stale with an empty list", s, err)
		}
		runner.On("apt list --upgradable", sys.Result{Stdout: []byte(`Listing...
bash/stable 5.2 amd64 [upgradable from: 5.1]
libc6/stable 2.36-9 amd64 [upgradable from: 2.36-8]
libc6/stable 2.36-9 i386 [upgradable from: 2.36-8]
nginx/stable 1.28.1 amd64 [upgradable from: 1.28.0]
WARNING: apt does not have a stable CLI interface.
`)}, nil)
		want := []Update{{"bash", "5.1", "5.2"}, {"libc6", "2.36-8", "2.36-9"}, {"nginx", "1.28.0", "1.28.1"}}
		live, err := m.SystemUpdates(ctx)
		if err != nil || !reflect.DeepEqual(live, want) {
			t.Fatalf("live = %+v, %v", live, err)
		}
		checked, err := m.RefreshSystem(ctx, true)
		if err != nil || checked.Stale || !reflect.DeepEqual(checked.Updates, want) {
			t.Fatalf("check = %+v, %v", checked, err)
		}
		cached, err := m.SystemStatus()
		if err != nil || cached.Stale || !reflect.DeepEqual(cached.Updates, want) {
			t.Fatalf("cached = %+v, %v", cached, err)
		}
		if lemp, _ := m.Status(); len(lemp.Updates) != 1 || lemp.Updates[0].Name != "nginx" {
			t.Fatalf("LEMP list = %+v", lemp.Updates)
		}
	})
	t.Run("dnf", func(t *testing.T) {
		runner := sys.NewFake()
		root := t.TempDir()
		seedEmptyAdvisories(t, root)
		m := Manager{Root: root, Runner: runner, Arch: "x86_64", Env: &state.Env{Family: "rhel", PHP: []state.PHP{{Ver: "8.4"}}}}
		runner.On("rpm -qa --qf %{NAME}\t%{EVR}\\n", sys.Result{Stdout: []byte("bash\t5.1-1\nkernel\t5.14-1\nphp84-php-fpm\t8.4.15-1\n")}, nil)
		runner.On("dnf -q -C repoquery --upgrades --latest-limit=1 --archlist=x86_64,noarch --qf %{name}\t%{evr}",
			sys.Result{Stdout: []byte("bash\t5.2-1\nphp84-php-fpm\t8.4.16-1\nnot-installed\t1.0-1\n")}, nil)
		live, err := m.SystemUpdates(ctx)
		want := []Update{{"bash", "5.1-1", "5.2-1"}, {"php84-php-fpm", "8.4.15-1", "8.4.16-1"}}
		if err != nil || !reflect.DeepEqual(live, want) {
			t.Fatalf("live = %+v, %v", live, err)
		}
		if got := m.UpgradeCmd(ScopeLEMP, live[1:]).String(); got != "dnf upgrade -y --setopt=obsoletes=0 php84-php-fpm" {
			t.Fatalf("LEMP command = %s", got)
		}
		if got := m.UpgradeCmd(ScopeSystem, live).String(); got != "dnf upgrade -y --setopt=obsoletes=0" {
			t.Fatalf("system command = %s", got)
		}
		if a := m.Affected(live); a.Nginx || a.DB || !reflect.DeepEqual(a.PHP, []string{"8.4"}) {
			t.Fatalf("affected = %+v", a)
		}
	})
}

func TestParseScope(t *testing.T) {
	for _, s := range []string{"lemp", "system"} {
		if got, err := ParseScope(s); err != nil || string(got) != s {
			t.Fatalf("ParseScope(%q) = %q, %v", s, got, err)
		}
	}
	if _, err := ParseScope("all"); err == nil {
		t.Fatal("accepted an unknown scope")
	}
}

func TestLEMPUpgradeWithoutValidNamesRunsNothing(t *testing.T) {
	runner := sys.NewFake()
	u := ui.New(ui.Options{Out: io.Discard, Err: io.Discard, Runner: runner})
	for _, family := range []string{"debian", "rhel"} {
		m := Manager{Root: t.TempDir(), Runner: runner, Env: &state.Env{Family: family}}
		upgraded, err := m.Upgrade(context.Background(), u, ScopeLEMP, []Update{{Name: "-y"}, {Name: "bad name"}})
		if err != nil || len(upgraded) != 0 {
			t.Fatalf("%s: upgraded = %+v, %v", family, upgraded, err)
		}
	}
	if lines := runner.Lines(); len(lines) != 0 {
		t.Fatalf("an upgrade with no valid LEMP names ran %v", lines)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestCoreInstalledExtraction(t *testing.T) {
	ctx := context.Background()
	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	feed := advisories.Feed{
		SchemaVersion: advisories.SchemaVersion,
		GeneratedAt:   fixedNow,
		Upstream: map[string][]advisories.Advisory{
			"mariadb": {{ID: "CVE-2026-0001", Severity: "HIGH", Ranges: []advisories.Range{{Introduced: "10.0.0"}}}},
			"mysql":   {{ID: "CVE-2026-0002", Severity: "HIGH", Ranges: []advisories.Range{{Introduced: "8.0.0"}}}},
			"nginx":   {{ID: "CVE-2026-0003", Severity: "HIGH", Ranges: []advisories.Range{{Introduced: "1.0.0"}}}},
			"php":     {{ID: "CVE-2026-0005", Severity: "HIGH", Ranges: []advisories.Range{{Introduced: "8.0.0"}}}},
			"redis":   {{ID: "CVE-2026-0006", Severity: "HIGH", Ranges: []advisories.Range{{Introduced: "7.0.0"}}}},
		},
		Distro: map[string]map[string][]advisories.DistroAdvisory{
			"debian:12": {
				"openssl": {{ID: "CVE-2026-0004", Severity: "HIGH", Fixed: "3.0.15-1~deb12u1"}},
			},
			"almalinux:9": {
				"openssl": {{ID: "CVE-2026-0004", Severity: "HIGH", Fixed: "1:3.0.7-28.el9"}},
			},
		},
	}
	feedBytes, err := json.Marshal(feed)
	if err != nil {
		t.Fatal(err)
	}
	advClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       io.NopCloser(bytes.NewReader(feedBytes)),
			}, nil
		}),
	}

	type extracted struct {
		Component string
		Package   string
		Installed string
	}
	collectExtracted := func(rep *advisories.Report) []extracted {
		if rep == nil {
			return nil
		}
		out := make([]extracted, 0, len(rep.Findings))
		for _, f := range rep.Findings {
			out = append(out, extracted{
				Component: f.Component,
				Package:   f.Package,
				Installed: f.Installed,
			})
		}
		return out
	}

	t.Run("debian", func(t *testing.T) {
		runner := sys.NewFake()
		m := New(Options{
			Root:   t.TempDir(),
			Runner: runner,
			Env: &state.Env{
				Family: "debian",
				OS:     "debian 12",
				PHP:    []state.PHP{{Ver: "8.3"}, {Ver: "8.4"}},
			},
			AdvisoryFeedURL: "https://advisories.example.test/advisories.json",
			AdvisoryClient:  advClient,
			Now:             func() time.Time { return fixedNow },
		})
		runner.On("apt list --upgradable", sys.Result{Stdout: []byte("Listing...\n")}, nil)
		runner.On("apt list --all-versions php8.3-*", sys.Result{}, nil)
		runner.On("apt list --all-versions php8.4-*", sys.Result{}, nil)
		runner.On("dpkg-query -W -f=${db:Status-Status}\t${Package}\t${Version}\\n", sys.Result{Stdout: []byte(
			"installed\tbash\t5.2.15-2\n" +
				"installed\tnginx\t1.26.3-1\n" +
				"installed\tphp8.3-cli\t8.3.14-1\n" +
				"installed\tphp8.3-fpm\t8.3.14-1\n" +
				"installed\tphp8.3-opcache\t8.3.14-1\n" +
				"installed\tphp8.4-cli\t8.4.2-1\n" +
				"installed\tmariadb-server\t1:10.11.6-0+deb12u1\n" +
				"installed\tredis-server\t5:7.0.15-1\n" +
				"installed\tlibssl3t64\t3.0.13-1~deb12u1\n" +
				"installed\topenssl\t3.0.13-1~deb12u1\n",
		)}, nil)

		refreshed, err := m.Refresh(ctx, true)
		if err != nil {
			t.Fatalf("Refresh() error = %v", err)
		}
		want := []extracted{
			{Component: "mariadb", Package: "mariadb-server", Installed: "1:10.11.6-0+deb12u1"},
			{Component: "nginx", Package: "nginx", Installed: "1.26.3-1"},
			{Component: "openssl", Package: "libssl3t64", Installed: "3.0.13-1~deb12u1"},
			{Component: "php", Package: "php8.3-fpm", Installed: "8.3.14-1"},
			{Component: "php", Package: "php8.4-cli", Installed: "8.4.2-1"},
			{Component: "redis", Package: "redis-server", Installed: "5:7.0.15-1"},
		}
		if got := collectExtracted(refreshed.Advisories); !reflect.DeepEqual(got, want) {
			t.Fatalf("Refresh(debian) extracted = %+v, want %+v", got, want)
		}
		cached, err := m.Status()
		if err != nil {
			t.Fatalf("Status() error = %v", err)
		}
		if got := collectExtracted(cached.Advisories); !reflect.DeepEqual(got, want) {
			t.Fatalf("Status(debian) extracted = %+v, want %+v", got, want)
		}
		checked, err := m.Check(ctx, ScopeLEMP, false)
		if err != nil {
			t.Fatalf("Check() error = %v", err)
		}
		if got := collectExtracted(checked.Advisories); !reflect.DeepEqual(got, want) {
			t.Fatalf("Check(debian) extracted = %+v, want %+v", got, want)
		}
	})

	t.Run("rhel", func(t *testing.T) {
		runner := sys.NewFake()
		m := New(Options{
			Root:   t.TempDir(),
			Runner: runner,
			Arch:   "x86_64",
			Env: &state.Env{
				Family: "rhel",
				OS:     "almalinux 9",
				PHP:    []state.PHP{{Ver: "8.4"}},
			},
			AdvisoryFeedURL: "https://advisories.example.test/advisories.json",
			AdvisoryClient:  advClient,
			Now:             func() time.Time { return fixedNow },
		})
		runner.On("dnf -q -C repoquery --available --latest-limit=1 --archlist=x86_64,noarch --qf %{name}\t%{evr} php84-php-*", sys.Result{}, nil)
		runner.On("dnf -q -C repoquery --upgrades --latest-limit=1 --archlist=x86_64,noarch --qf %{name}\t%{evr}", sys.Result{}, nil)
		runner.On("rpm -qa --qf %{NAME}\t%{EVR}\\n", sys.Result{Stdout: []byte(
			"bash\t5.1.8-9.el9\n" +
				"nginx\t1:1.26.3-1.el9\n" +
				"php84-php-cli\t8.4.2-1.el9.remi\n" +
				"php84-php-fpm\t8.4.2-1.el9.remi\n" +
				"php84-php-pecl-redis6\t6.0.2-1.el9.remi\n" +
				"MariaDB-server\t10.11.8-1.el9\n" +
				"mysql-community-server\t8.4.3-1.el9\n" +
				"redis\t7.2.4-1.el9\n" +
				"openssl-libs\t1:3.0.7-27.el9\n",
		)}, nil)

		refreshed, err := m.Refresh(ctx, true)
		if err != nil {
			t.Fatalf("Refresh() error = %v", err)
		}
		want := []extracted{
			{Component: "mariadb", Package: "MariaDB-server", Installed: "10.11.8-1.el9"},
			{Component: "mysql", Package: "mysql-community-server", Installed: "8.4.3-1.el9"},
			{Component: "nginx", Package: "nginx", Installed: "1:1.26.3-1.el9"},
			{Component: "openssl", Package: "openssl-libs", Installed: "1:3.0.7-27.el9"},
			{Component: "php", Package: "php84-php-fpm", Installed: "8.4.2-1.el9.remi"},
			{Component: "redis", Package: "redis", Installed: "7.2.4-1.el9"},
		}
		if got := collectExtracted(refreshed.Advisories); !reflect.DeepEqual(got, want) {
			t.Fatalf("Refresh(rhel) extracted = %+v, want %+v", got, want)
		}
		cached, err := m.Status()
		if err != nil {
			t.Fatalf("Status() error = %v", err)
		}
		if got := collectExtracted(cached.Advisories); !reflect.DeepEqual(got, want) {
			t.Fatalf("Status(rhel) extracted = %+v, want %+v", got, want)
		}
		checked, err := m.Check(ctx, ScopeLEMP, false)
		if err != nil {
			t.Fatalf("Check() error = %v", err)
		}
		if got := collectExtracted(checked.Advisories); !reflect.DeepEqual(got, want) {
			t.Fatalf("Check(rhel) extracted = %+v, want %+v", got, want)
		}
	})
}

func TestRefreshEvaluatesAdvisoriesAndStatuses(t *testing.T) {
	ctx := context.Background()
	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "os-release"), []byte("ID=debian\nVERSION_ID=\"12\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	feed := advisories.Feed{
		SchemaVersion: advisories.SchemaVersion,
		GeneratedAt:   fixedNow.Add(-1 * time.Hour),
		Upstream: map[string][]advisories.Advisory{
			"nginx": {
				{
					ID:       "CVE-2025-1001",
					Severity: "HIGH",
					CVSS:     7.5,
					Ranges:   []advisories.Range{{Introduced: "1.26.0", Fixed: "1.26.4"}},
				},
			},
			"redis": {
				{
					ID:       "CVE-2025-2002",
					Severity: "CRITICAL",
					CVSS:     9.8,
					KEV:      true,
					Ranges:   []advisories.Range{{Introduced: "7.0.0", Fixed: "7.0.20"}},
				},
			},
			"php": {
				{
					ID:       "CVE-2025-3003",
					Severity: "MEDIUM",
					CVSS:     5.3,
					Ranges:   []advisories.Range{{Introduced: "8.1.0"}},
				},
			},
		},
		Distro: map[string]map[string][]advisories.DistroAdvisory{
			"debian:12": {
				"openssl": {
					{
						ID:       "CVE-2025-4004",
						Severity: "HIGH",
						CVSS:     7.8,
						Fixed:    "3.0.15-1~deb12u1",
					},
				},
			},
		},
		EOL: map[string]map[string]string{
			"php": {
				"8.1": "2025-12-31",
			},
		},
	}
	feedBytes, err := json.Marshal(feed)
	if err != nil {
		t.Fatal(err)
	}

	runner := sys.NewFake()
	on := func(line, out string) { runner.On(line, sys.Result{Stdout: []byte(out)}, nil) }
	on("apt list --upgradable", "Listing...\n"+
		"nginx/stable 1.26.4 amd64 [upgradable from: 1.26.3]\n"+
		"libssl3/stable 3.0.15-1~deb12u1 amd64 [upgradable from: 3.0.13-1~deb12u1]\n")
	on("apt list --all-versions php8.1-*", "")
	on("dpkg-query -W -f=${db:Status-Status}\t${Package}\t${Version}\\n",
		"installed\tnginx\t1.26.3-1\n"+
			"installed\tredis-server\t5:7.0.15-1\n"+
			"installed\tphp8.1-fpm\t8.1.31-1\n"+
			"installed\tlibssl3\t3.0.13-1~deb12u1\n")

	m := Manager{
		Root:            root,
		Runner:          runner,
		Env:             &state.Env{Family: "debian", DB: state.DB{Engine: "mariadb"}, PHP: []state.PHP{{Ver: "8.1"}}},
		AdvisoryFeedURL: "https://advisories.example.test/advisories.json",
		AdvisoryClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Status:     "200 OK",
					Header:     http.Header{"ETag": []string{`"v1"`}},
					Body:       io.NopCloser(bytes.NewReader(feedBytes)),
				}, nil
			}),
		},
		Now: func() time.Time { return fixedNow },
	}

	status, err := m.Refresh(ctx, true)
	if err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	if status.Advisories == nil {
		t.Fatal("Refresh() status.Advisories is nil")
	}
	rep := status.Advisories
	if rep.Stale || rep.Error != "" {
		t.Fatalf("unexpected advisory stale/error: stale=%v err=%q", rep.Stale, rep.Error)
	}
	if rep.Summary.Critical != 1 || rep.Summary.High != 2 || rep.Summary.Medium != 1 ||
		rep.Summary.KEV != 1 || rep.Summary.EOL != 1 || rep.Summary.FixAvailable != 2 {
		t.Fatalf("unexpected advisory summary: %+v", rep.Summary)
	}

	byID := make(map[string]advisories.Finding, len(rep.Findings))
	for _, f := range rep.Findings {
		byID[f.ID] = f
	}
	if byID["CVE-2025-1001"].Status != advisories.StatusFixAvailable {
		t.Errorf("nginx status = %q, want %q", byID["CVE-2025-1001"].Status, advisories.StatusFixAvailable)
	}
	if byID["CVE-2025-4004"].Status != advisories.StatusFixAvailable {
		t.Errorf("openssl status = %q, want %q", byID["CVE-2025-4004"].Status, advisories.StatusFixAvailable)
	}
	if byID["CVE-2025-2002"].Status != advisories.StatusNoFixYet {
		t.Errorf("redis status = %q, want %q", byID["CVE-2025-2002"].Status, advisories.StatusNoFixYet)
	}
	if byID["CVE-2025-3003"].Status != advisories.StatusEOLBranch {
		t.Errorf("php status = %q, want %q", byID["CVE-2025-3003"].Status, advisories.StatusEOLBranch)
	}

	lempCached, err := m.Status()
	if err != nil || lempCached.Advisories == nil || len(lempCached.Advisories.Findings) != 4 {
		t.Fatalf("Status() advisories = %+v, err = %v", lempCached.Advisories, err)
	}
	sysCached, err := m.SystemStatus()
	if err != nil || sysCached.Advisories == nil || len(sysCached.Advisories.Findings) != 4 {
		t.Fatalf("SystemStatus() advisories = %+v, err = %v", sysCached.Advisories, err)
	}
}

func TestRefreshOfflineAdvisoryFallback(t *testing.T) {
	ctx := context.Background()
	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	t.Run("uses_cached_feed_when_sync_fails", func(t *testing.T) {
		root := t.TempDir()
		feed := advisories.Feed{
			SchemaVersion: advisories.SchemaVersion,
			GeneratedAt:   fixedNow.Add(-48 * time.Hour),
			Upstream: map[string][]advisories.Advisory{
				"nginx": {
					{
						ID:       "CVE-2025-9999",
						Severity: "HIGH",
						Ranges:   []advisories.Range{{Introduced: "1.26.0", Fixed: "1.26.4"}},
					},
				},
			},
		}
		feedBytes, err := json.Marshal(feed)
		if err != nil {
			t.Fatal(err)
		}

		cachePath := filepath.Join(root, "var", "cache", "meow-lemp", "advisories.json")
		if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cachePath, feedBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		staleTime := time.Now().Add(-48 * time.Hour)
		if err := os.Chtimes(cachePath, staleTime, staleTime); err != nil {
			t.Fatal(err)
		}

		runner := sys.NewFake()
		runner.On("apt list --upgradable", sys.Result{Stdout: []byte("Listing...\n")}, nil)
		runner.On("dpkg-query -W -f=${db:Status-Status}\t${Package}\t${Version}\\n",
			sys.Result{Stdout: []byte("installed\tnginx\t1.26.3-1\n")}, nil)

		m := Manager{
			Root:            root,
			Runner:          runner,
			Env:             &state.Env{Family: "debian", OS: "debian 12", DB: state.DB{Engine: "mariadb"}},
			AdvisoryFeedURL: "https://advisories.example.test/advisories.json",
			AdvisoryClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					return nil, errors.New("network unreachable")
				}),
			},
			Now: func() time.Time { return fixedNow },
		}

		status, err := m.Refresh(ctx, true)
		if err != nil || status.Error != "" || status.Stale {
			t.Fatalf("Refresh() = %+v, %v; want package check to succeed", status, err)
		}
		if status.Advisories == nil || !status.Advisories.Stale || status.Advisories.Error == "" {
			t.Fatalf("expected stale advisory report with error, got %+v", status.Advisories)
		}
		if len(status.Advisories.Findings) != 1 || status.Advisories.Findings[0].ID != "CVE-2025-9999" {
			t.Fatalf("expected cached finding CVE-2025-9999, got %+v", status.Advisories.Findings)
		}
	})

	t.Run("no_cache_and_sync_fails_soft", func(t *testing.T) {
		root := t.TempDir()
		runner := sys.NewFake()
		runner.On("apt list --upgradable", sys.Result{Stdout: []byte("Listing...\n")}, nil)
		runner.On("dpkg-query -W -f=${db:Status-Status}\t${Package}\t${Version}\\n",
			sys.Result{Stdout: []byte("installed\tnginx\t1.26.3-1\n")}, nil)

		m := Manager{
			Root:            root,
			Runner:          runner,
			Env:             &state.Env{Family: "debian", OS: "debian 12", DB: state.DB{Engine: "mariadb"}},
			AdvisoryFeedURL: "https://advisories.example.test/advisories.json",
			AdvisoryClient: &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					return nil, errors.New("offline")
				}),
			},
			Now: func() time.Time { return fixedNow },
		}

		status, err := m.Refresh(ctx, true)
		if err != nil || status.Error != "" || status.Stale {
			t.Fatalf("Refresh() = %+v, %v; want package check to succeed", status, err)
		}
		if status.Advisories == nil || !status.Advisories.Stale || status.Advisories.Error == "" || len(status.Advisories.Findings) != 0 {
			t.Fatalf("unexpected advisory report: %+v", status.Advisories)
		}
	})
}
