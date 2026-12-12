package packages

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func TestAPTRefreshKeepsLastSuccessAndDiscoversModules(t *testing.T) {
	ctx := context.Background()
	runner := sys.NewFake()
	m := Manager{Root: t.TempDir(), Runner: runner, Env: &state.Env{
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
	m := Manager{Root: t.TempDir(), Runner: runner, Arch: "aarch64", Env: &state.Env{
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
		m := Manager{Root: t.TempDir(), Runner: runner, Env: &state.Env{Family: "debian", DB: state.DB{Engine: "mariadb"}}}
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
		m := Manager{Root: t.TempDir(), Runner: runner, Arch: "x86_64", Env: &state.Env{Family: "rhel", PHP: []state.PHP{{Ver: "8.4"}}}}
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
