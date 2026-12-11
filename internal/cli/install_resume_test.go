package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/pma"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func TestPendingAppRecordsKeepChoicesWithoutPassword(t *testing.T) {
	const password = "fixture-private-password"
	settings := map[string]string{
		"MEOW_WP_DOMAIN": "blog.example.com", "MEOW_WP_CORE": "y", "MEOW_WP_ADMIN_USER": "editor",
		"MEOW_WP_ADMIN_EMAIL": "editor@example.com", "MEOW_WP_TITLE": "Blog", "MEOW_WP_ADMIN_PASSWORD": password,
		"MEOW_LARAVEL_DOMAIN": "app.example.com", "MEOW_LARAVEL_CRON": "y",
	}
	env := cliEnv{getenv: func(key string) string { return settings[key] }, ui: ui.New(ui.Options{Out: &bytes.Buffer{}})}
	env.prompter = &ui.Prompter{UI: env.ui, Getenv: env.getenv}
	plan, err := env.prepareInstallExtras([]string{"wp", "laravel"}, "mariadb", false, panelDNSReview{})
	if err != nil {
		t.Fatal(err)
	}
	if plan[0].wordPressAdmin == nil || plan[0].wordPressAdmin.Password != password {
		t.Fatal("the fixture did not prepare the WordPress password")
	}

	root := t.TempDir()
	if err := writePendingApps(root, pendingAppRecords(plan)); err != nil {
		t.Fatal(err)
	}
	store := state.Store{Root: root}
	body, err := os.ReadFile(store.PendingAppsFile())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte(password)) {
		t.Fatalf("the record holds the WordPress password: %s", body)
	}
	apps, err := store.LoadPendingApps()
	if err != nil || len(apps) != 2 {
		t.Fatalf("pending apps = %+v, %v", apps, err)
	}
	wantWP := state.PendingWordPress{Core: true, AdminUser: "editor", AdminEmail: "editor@example.com", Title: "Blog"}
	if apps[0].WordPress == nil || *apps[0].WordPress != wantWP {
		t.Fatalf("WordPress choices = %+v, want %+v", apps[0].WordPress, wantWP)
	}
	if apps[1].LaravelScheduler == nil || !*apps[1].LaravelScheduler {
		t.Fatalf("Laravel scheduler choice = %v", apps[1].LaravelScheduler)
	}

	// Skipping the admin account is a choice too.
	plan[0].wordPressAdmin = nil
	plan[1].laravelScheduler = false
	records := pendingAppRecords(plan)
	if records[0].WordPress == nil || *records[0].WordPress != (state.PendingWordPress{}) ||
		records[1].LaravelScheduler == nil || *records[1].LaravelScheduler {
		raw, _ := json.Marshal(records)
		t.Fatalf("declined choices were not recorded: %s", raw)
	}
}

func TestResumePresetsKeepEnvChoices(t *testing.T) {
	scheduler := true
	apps := []state.PendingApp{
		{Name: "wp", Domain: "blog.example.com", WordPress: &state.PendingWordPress{Core: true, AdminUser: "recorded", AdminEmail: "recorded@example.com", Title: "Recorded"}},
		{Name: "laravel", Domain: "app.example.com", LaravelScheduler: &scheduler},
	}
	settings := map[string]string{
		"MEOW_WP_ADMIN_USER": "from-env", "MEOW_WP_TITLE": "Env title", "MEOW_LARAVEL_CRON": "n",
		"MEOW_WP_ADMIN_PASSWORD": "fixture-private-password",
	}
	env := cliEnv{getenv: func(key string) string { return settings[key] }, ui: ui.New(ui.Options{Out: &bytes.Buffer{}})}
	env.prompter = &ui.Prompter{UI: env.ui, Getenv: env.getenv}
	restore := env.withPresets(env.resumePresets(apps))
	plan, err := env.prepareInstallExtras([]string{"wp", "laravel"}, "mariadb", false, panelDNSReview{})
	restore()
	if err != nil {
		t.Fatal(err)
	}
	admin := plan[0].wordPressAdmin
	if plan[0].siteDomain != "blog.example.com" || admin == nil || admin.User != "from-env" ||
		admin.Email != "recorded@example.com" || admin.Title != "Env title" || admin.Password != "fixture-private-password" {
		t.Fatalf("WordPress plan = %+v, %+v", plan[0], admin)
	}
	if plan[1].siteDomain != "app.example.com" || plan[1].laravelScheduler {
		t.Fatalf("Laravel plan = %+v, want the env scheduler answer", plan[1])
	}

	// With nothing in the env, the recorded choices answer.
	settings = map[string]string{}
	restore = env.withPresets(env.resumePresets(apps))
	plan, err = env.prepareInstallExtras([]string{"wp", "laravel"}, "mariadb", false, panelDNSReview{})
	restore()
	if err != nil {
		t.Fatal(err)
	}
	if admin := plan[0].wordPressAdmin; admin == nil || admin.User != "recorded" || admin.Title != "Recorded" || !plan[1].laravelScheduler {
		t.Fatalf("plan from the record = %+v, %+v", plan, admin)
	}

	// Declining the admin account in the env beats a recorded yes.
	settings = map[string]string{"MEOW_WP_CORE": "n"}
	apps[0].WordPress = &state.PendingWordPress{Core: true, AdminUser: "recorded"}
	restore = env.withPresets(env.resumePresets(apps))
	plan, err = env.prepareInstallExtras([]string{"wp"}, "mariadb", false, panelDNSReview{})
	restore()
	if err != nil || plan[0].wordPressAdmin != nil {
		t.Fatalf("WordPress admin = %+v, %v; want the env decline", plan[0].wordPressAdmin, err)
	}
}

// installedApp makes app look installed on domain under root.
func installedApp(t *testing.T, root, app, domain string) {
	t.Helper()
	write := func(path string, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), mode); err != nil {
			t.Fatal(err)
		}
	}
	vhost := func(typ string) {
		if err := site.In(nginx.At(root)).Write(domain, typ, "8.3", "", "server {}\n"); err != nil {
			t.Fatal(err)
		}
	}
	register := func() {
		e := isolation.Entry{Domain: domain, ID: "0123abcd", User: "site-0123abcd", UID: 2001, GID: 2001, State: isolation.StateActive}
		if err := isolation.RegistryAt(root).Put(e); err != nil {
			t.Fatal(err)
		}
	}
	switch app {
	case "pma":
		write(filepath.Join(root, "usr/share/phpmyadmin/index.php"), 0o644)
		if err := (state.Store{Root: root}).Set(pma.StateKey, domain); err != nil {
			t.Fatal(err)
		}
	case "composer":
		write(filepath.Join(root, "usr/local/bin/composer"), 0o755)
	case "certbot":
		// The host's LookPath finds it.
	case "panel":
		vhost("panel")
	case "wp":
		register()
		vhost("wordpress")
	case "laravel":
		register()
		vhost("laravel")
	default:
		t.Fatalf("no fixture for %q", app)
	}
}

func certbotOnPath(name string) (string, error) {
	if name == "certbot" {
		return "/usr/bin/certbot", nil
	}
	return "", errors.New("not found")
}

func TestInstallResumeSkipsInstalledApps(t *testing.T) {
	domains := map[string]string{"pma": "db.example.com", "panel": "panel.example.com", "wp": "blog.example.com", "laravel": "app.example.com"}
	for _, app := range []string{"pma", "composer", "certbot", "panel", "wp", "laravel"} {
		t.Run(app, func(t *testing.T) {
			root := t.TempDir()
			setupInstalledRoot(t, root)
			installedApp(t, root, app, domains[app])
			if err := writePendingApps(root, []state.PendingApp{{Name: app, Domain: domains[app]}}); err != nil {
				t.Fatal(err)
			}
			runner := &fakeRunner{}
			h := testHost(root, nil, false, runner)
			h.LookPath = certbotOnPath
			code, out, stderr := runWith(h, "install", "--resume")
			label := map[string]string{"pma": "phpMyAdmin", "composer": "Composer", "certbot": "Certbot", "panel": "Control panel", "wp": "WordPress", "laravel": "Laravel"}[app]
			if code != 0 || !strings.Contains(out, "Already installed: "+label+"; skipping") || !strings.Contains(out, "Nothing to resume") ||
				strings.Contains(out, "Continuing with optional apps") || strings.Contains(out, "Installing ") {
				t.Fatalf("resume exited %d\n%s\n%s", code, out, stderr)
			}
			// Only startup's vhost migration may touch nginx; nothing installs.
			for _, call := range runner.calls {
				if call.Name != "nginx" && !slices.Equal(call.Args, []string{"reload", "nginx"}) {
					t.Errorf("resume ran a command for an installed app: %v", call)
				}
			}
			if pending, err := (state.Store{Root: root}).LoadPendingApps(); err != nil || pending != nil {
				t.Fatalf("pending apps after skipping every app = %v, %v", pending, err)
			}
		})
	}
}

func TestInstallResumeTrimsSkippedAppsFromRecord(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	installedApp(t, root, "composer", "")
	if err := writePendingApps(root, []state.PendingApp{{Name: "composer"}, {Name: "certbot"}}); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{}
	var out, stderr bytes.Buffer
	cmd := NewRootWith(&out, &stderr, testHost(root, nil, true, runner))
	cmd.SetIn(strings.NewReader("n\n"))
	cmd.SetArgs([]string{"install", "--resume"})
	if _, err := cmd.ExecuteC(); err != nil {
		t.Fatalf("resume: %v\n%s\n%s", err, out.String(), stderr.String())
	}
	got := out.String()
	if !strings.Contains(got, "Already installed: Composer; skipping") || !strings.Contains(got, "Continuing with optional apps: Certbot\n") {
		t.Fatalf("resume did not skip Composer and continue with Certbot\n%s", got)
	}
	pending, err := (state.Store{Root: root}).LoadPendingApps()
	if err != nil || !slices.Equal(pending, []state.PendingApp{{Name: "certbot"}}) {
		t.Fatalf("pending apps = %v, %v; want only Certbot", pending, err)
	}
}

func TestInstallResumeKeepsPMAInstalledOnAnotherDomain(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	installedApp(t, root, "pma", "old.example.com")
	record := []state.PendingApp{{Name: "pma", Domain: "db.example.com"}}
	if err := writePendingApps(root, record); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{fn: func(sys.Cmd) (sys.Result, error) { return sys.Result{}, nil }}
	code, out, stderr := runWith(testHost(root, nil, false, runner), "install", "--resume", "--dry-run")
	if code != 0 || strings.Contains(out, "Already installed") || !strings.Contains(out, "Would install phpMyAdmin on db.example.com") {
		t.Fatalf("resume exited %d, want phpMyAdmin planned on the new domain\n%s\n%s", code, out, stderr)
	}
	if pending, err := (state.Store{Root: root}).LoadPendingApps(); err != nil || !slices.Equal(pending, record) {
		t.Fatalf("pending apps = %v, %v", pending, err)
	}
}
