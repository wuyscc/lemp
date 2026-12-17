package cli

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/hostlock"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func TestInstallGuidedPanelReviewsBeforeApplying(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
		env               map[string]string
		dry               bool
	}{
		{name: "decline", input: "2\npanel.example.com\n2\n\n\ngate\nprivate-gate-password\n2\n", env: map[string]string{"MEOW_PANEL_HTPASSWD": "y"}, want: "Installation cancelled"},
		{name: "multiple PHP preview", input: "3\n1\n1\n1,2\n2\n1\n1\n", want: "Default PHP for new sites: 8.3", dry: true, env: map[string]string{"MEOW_NGINX_TRACK": "stable"}},
		{name: "custom skips optional apps", input: "3\n1\n1\n2\n", want: "Installation cancelled", env: map[string]string{
			"MEOW_NGINX_TRACK": "stable", "MEOW_PHP_VERSION": "8.3", "MEOW_PHP_ADD_MORE": "n",
		}},
		{name: "custom chooses apps", input: "3\n1\n2\n2,4\n2\n", want: "Composer", env: map[string]string{
			"MEOW_NGINX_TRACK": "stable", "MEOW_PHP_VERSION": "8.3", "MEOW_PHP_ADD_MORE": "n",
		}},
		{name: "correct invalid domain", input: "2\ninvalid domain\npanel.example.com\n2\n\n\n2\n", want: "enter a valid domain"},
		{name: "wordpress requires database", input: "1\n", want: "wordpress requires", env: map[string]string{"MEOW_EXTRAS": "wp"}},
		{name: "preview panel", input: "2\npanel.example.com\n1\nadmin@example.com\n\n\n1\n", want: "Would install Control panel on panel.example.com", dry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for name, content := range map[string]string{
				"proc/meminfo":                          "MemTotal:        2097152 kB\n",
				"etc/os-release":                        "ID=ubuntu\nVERSION_ID=\"24.04\"\n",
				"var/cache/meow-lemp/php.ubuntu24.rows": "8.4|false|2030-12-31|2024-11-21|y\n8.3|false|2030-12-31|2023-11-23|y\n",
			} {
				path := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			runner := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
				if c.Name == "systemctl" && len(c.Args) > 0 && (c.Args[0] == "is-active" || c.Args[0] == "is-enabled") {
					return sys.Result{}, errors.New("inactive")
				}
				if c.Name == "nft" && len(c.Args) > 0 && c.Args[0] == "-j" {
					return sys.Result{Stdout: []byte(`{"nftables":[]}`)}, nil
				}
				return sys.Result{}, nil
			}}
			choice, input, _ := strings.Cut(tc.input, "\n")
			env := map[string]string{"MEOW_DB_ENGINE": "none", "MEOW_INSTALL_PROFILE": map[string]string{"1": "web", "2": "panel", "3": "custom"}[choice]}
			for name, value := range tc.env {
				env[name] = value
			}
			h := testHost(root, env, true, runner)
			h.LookPath = func(string) (string, error) { return "/usr/bin/jq", nil }
			var out, stderr bytes.Buffer
			cmd := NewRootWith(&out, &stderr, h)
			cmd.SetIn(strings.NewReader(input))
			args := []string{"install"}
			if tc.dry {
				args = append(args, "--dry-run")
			}
			cmd.SetArgs(args)
			_, err := cmd.ExecuteC()
			if tc.name == "wordpress requires database" {
				if err == nil || !strings.Contains(strings.ToLower(err.Error()), tc.want) {
					t.Fatalf("expected domain validation error, got %v", err)
				}
			} else if tc.name == "custom skips optional apps" || tc.name == "custom chooses apps" || tc.name == "correct invalid domain" {
				got := out.String() + stderr.String()
				if err != nil || !strings.Contains(got, tc.want) ||
					tc.name == "custom skips optional apps" && !strings.Contains(got, "Optional apps\n  * None") ||
					tc.name == "custom chooses apps" && !strings.Contains(got, "Optional apps\n  * Composer\n  * Certbot") {
					t.Fatalf("expected the review after the guided choices, err=%v\n%s", err, got)
				}
			} else if tc.dry {
				if err != nil || !strings.Contains(out.String(), tc.want) {
					t.Fatalf("expected panel preview, err=%v\n%s", err, out.String())
				}
			} else {
				got := out.String()
				review := strings.Index(got, "Review installation")
				domain := strings.Index(got, "Control panel on panel.example.com")
				summary := strings.Index(got, "Stack and system changes")
				confirm := strings.Index(got, "Apply this install plan")
				if err != nil || review < 0 || summary <= review || domain <= summary || confirm <= domain || !strings.Contains(got, tc.want) {
					t.Fatalf("expected complete plan before confirmation, err=%v\n%s", err, got)
				}
				basic := strings.Index(got, "Panel Basic Auth: gate (use supplied password)")
				if basic < 0 || basic >= confirm || strings.Contains(got, "private-gate-password") {
					t.Fatalf("expected Basic Auth choice with no password before approval:\n%s", got)
				}
				if !strings.Contains(got, "Edition: CLI + web panel") || !strings.Contains(got, "site isolation, nftables firewall, and Fail2ban") {
					t.Fatalf("installation summary was incomplete:\n%s", got)
				}
				if strings.Contains(got, "Nginx release track") || strings.Contains(got, "Additional PHP version") {
					t.Fatalf("guided setup displayed advanced questions:\n%s", got)
				}
			}
			for _, call := range runner.calls {
				switch call.Name {
				case "apt", "apt-get", "dnf", "yum":
					t.Errorf("package operation ran before approval: %v", call)
				}
			}
			if _, err := os.Stat(filepath.Join(root, "etc/lemp/env.json")); !os.IsNotExist(err) {
				t.Fatalf("install wrote environment before approval: %v", err)
			}
		})
	}
}

func TestInstallAppliesReviewedLaravel(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing bool
		php      string
	}{
		{name: "fresh install", php: "8.4"},
		{name: "extras only", existing: true, php: "8.3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			composer := filepath.Join(root, "usr/local/bin/composer")
			files := map[string]string{
				"usr/local/bin/composer": "composer fixture",
			}
			args := []string{"install"}
			input := "1\n" // approve the install plan
			env := map[string]string{
				"MEOW_EXTRAS":         "laravel",
				"MEOW_LARAVEL_DOMAIN": " Laravel.Example.COM ",
			}
			if tc.existing {
				setupInstalledRoot(t, root)
				files["etc/nginx/nginx.conf"] = "user meow-web;\n"
				files["etc/nginx/conf.d/00-meow-isolation.conf"] = "disable_symlinks if_not_owner;\n"
				files["etc/php/8.3/fpm/conf.d/.keep"] = ""
				files["etc/php/8.4/fpm/conf.d/.keep"] = ""
				args = append(args, "--extras-only")
				input = "y\n" // apply the optional setup
			} else {
				files["etc/os-release"] = "ID=ubuntu\nVERSION_ID=\"24.04\"\n"
				files["etc/nginx/nginx.conf"] = "user nginx;\nworker_processes auto;\nevents { worker_connections 768; }\nhttp {}\n"
				files["var/cache/meow-lemp/php.ubuntu24.rows"] = "8.4|false|2030-12-31|2024-11-21|y\n8.3|false|2030-12-31|2023-11-23|y\n"
				for _, php := range []string{"8.4", "8.3"} {
					files["etc/php/"+php+"/fpm/pool.d/www.conf"] = "[www]\nuser = www-data\ngroup = www-data\npm = dynamic\npm.max_children = 5\n"
				}
				env["MEOW_INSTALL_PROFILE"] = "web"
				env["MEOW_DB_ENGINE"] = "none"
				env["MEOW_PHP_VERSION"] = tc.php
				env["MEOW_PHP_EXTRA"] = "8.3"
			}
			for name, body := range files {
				path := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			const domain = "laravel.example.com"
			var projectPHP string
			uids := map[string]bool{}
			runner := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
				switch c.Name {
				case "id", "getent":
					if len(c.Args) > 0 && !uids[c.Args[len(c.Args)-1]] {
						return sys.Result{}, &sys.ExitError{Cmd: c, Code: 1}
					}
				case "useradd", "meow":
					for _, a := range c.Args {
						uids[a] = true
					}
				}
				if c.Name == "systemctl" && len(c.Args) > 0 && (c.Args[0] == "is-active" || c.Args[0] == "is-enabled") {
					return sys.Result{}, errors.New("inactive")
				}
				if c.Name == "nft" && len(c.Args) > 0 && c.Args[0] == "-j" {
					return sys.Result{Stdout: []byte(`{"nftables":[]}`)}, nil
				}
				if c.Name == "apt-cache" {
					return sys.Result{Stdout: []byte("Candidate: 1.0\n")}, nil
				}
				if len(c.Args) > 3 && c.Args[0] == composer && c.Args[1] == "create-project" {
					probeInstallLock(t, root)
					projectPHP = c.Name
					return sys.Result{}, os.WriteFile(filepath.Join(c.Args[3], ".env"), nil, 0o644)
				}
				return sys.Result{}, nil
			}}
			var out, stderr bytes.Buffer
			h := testHost(root, env, true, runner)
			h.Lookup = func(u string) (int, int, error) {
				if u == "meow-web" || uids[u] {
					return 1000, 1000, nil
				}
				return 0, 0, os.ErrNotExist
			}
			getenv := h.Getenv
			h.Getenv = func(name string) string {
				if name == "MEOW_LARAVEL_CRON" {
					if strings.Contains(out.String(), "Laravel on "+domain) {
						return "n"
					}
					return "y"
				}
				return getenv(name)
			}
			h.LookPath = func(string) (string, error) { return "/usr/bin/jq", nil }
			cmd := NewRootWith(&out, &stderr, h)
			cmd.SetIn(strings.NewReader(input))
			cmd.SetArgs(args)
			if _, err := cmd.ExecuteC(); err != nil {
				t.Fatalf("install: %v\n%s", err, out.String())
			}
			if !tc.existing && !strings.Contains(out.String(), "Default PHP for new sites: "+tc.php) {
				t.Fatalf("missing primary PHP version in review\n%s", out.String())
			}
			cron, err := os.ReadFile(filepath.Join(root, "etc/cron.d/meow-lemp-laravel-example-com"))
			phpCLI := "php" + tc.php
			if err != nil || !strings.Contains(string(cron), phpCLI+" artisan schedule:run") {
				t.Fatalf("Laravel scheduler did not use the preset and primary PHP, cron=%q, err=%v\n%s", cron, err, out.String())
			}
			if projectPHP != phpCLI {
				t.Errorf("Laravel project used %q, want %s", projectPHP, phpCLI)
			}
		})
	}
}

func TestInstallExtrasKeepsOrderAndReportsRemainingChoices(t *testing.T) {
	for _, dry := range []bool{true, false} {
		name := "install failure"
		if dry {
			name = "preview"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			setupInstalledRoot(t, root)
			installCalls := 0
			runner := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
				if c.Name == "apt-get" && slices.Contains(c.Args, "certbot") {
					probeInstallLock(t, root)
					installCalls++
					if installCalls == 2 {
						return sys.Result{}, errors.New("fixture package failure")
					}
				}
				return sys.Result{}, nil
			}}
			host := testHost(root, map[string]string{"MEOW_EXTRAS": "certbot,certbot,composer"}, false, runner)
			host.onOpen = func(e *cliEnv) { e.http.Transport = composerDownloads(t) }
			args := []string{"install", "--extras-only", "--dry-run"}
			if !dry {
				// Only setup and resume keep the record that a failure resumes from.
				if err := writePendingApps(root, []state.PendingApp{{Name: "certbot"}, {Name: "certbot"}, {Name: "composer"}}); err != nil {
					t.Fatal(err)
				}
				args = []string{"install", "--resume"}
			}
			code, out, stderr := runWith(host, args...)
			if dry {
				if code != 0 || installCalls != 0 || strings.Count(out, "Would install Certbot") != 2 ||
					!strings.Contains(out, "Would install Composer") {
					t.Fatalf("preview made %d install calls and exited %d\n%s\n%s", installCalls, code, out, stderr)
				}
				return
			}
			if code == 0 || installCalls != 2 || strings.Count(out, "] Installing Certbot\n") != 2 ||
				strings.Count(out, "+ Installing Certbot") != 1 || !strings.Contains(out, "Failed: Installing Certbot") ||
				!strings.Contains(out, "Core stack installed, Certbot") || !strings.Contains(out, "Still pending") ||
				!strings.Contains(out, "Composer") || strings.Contains(out, "Installing Composer") ||
				!strings.Contains(out, "sudo meow install --resume") {
				t.Fatalf("install made %d install calls and exited %d\n%s\n%s", installCalls, code, out, stderr)
			}
			pending, err := (state.Store{Root: root}).LoadPendingApps()
			if err != nil || !slices.Equal(pending, []state.PendingApp{{Name: "certbot"}, {Name: "composer"}}) {
				t.Fatalf("pending apps = %v, %v", pending, err)
			}
			code, out, stderr = runWith(host, "install", "--resume")
			if code != 0 || installCalls != 3 || !strings.Contains(out, "Continuing with optional apps: Certbot, Composer") ||
				!strings.Contains(out, "Optional apps installed") {
				t.Fatalf("resume made %d install calls and exited %d\n%s\n%s", installCalls, code, out, stderr)
			}
			if pending, err := (state.Store{Root: root}).LoadPendingApps(); err != nil || pending != nil {
				t.Fatalf("pending apps after resume = %v, %v", pending, err)
			}
			code, out, _ = runWith(host, "install", "--resume")
			if code != 0 || !strings.Contains(out, "Nothing to resume") {
				t.Fatalf("second resume exited %d\n%s", code, out)
			}
		})
	}
}

// composerDownloads serves the Composer installer and its signature, so a
// Composer install runs without the network.
func composerDownloads(t *testing.T) http.RoundTripper {
	const installer = "<?php // composer installer fixture"
	sum := sha512.Sum384([]byte(installer))
	return installReviewTransport(func(req *http.Request) (*http.Response, error) {
		body := installer
		switch req.URL.String() {
		case "https://composer.github.io/installer.sig":
			body = hex.EncodeToString(sum[:])
		case "https://getcomposer.org/installer":
		default:
			t.Errorf("unexpected download %s", req.URL)
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})
}

func TestInstallExtrasOnlyConfirmsEveryPlan(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		apply       bool
	}{
		{name: "decline", input: "n\n"},
		{name: "accept", input: "y\n", apply: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			setupInstalledRoot(t, root)
			runner := &fakeRunner{}
			var out, stderr bytes.Buffer
			cmd := NewRootWith(&out, &stderr, testHost(root, map[string]string{"MEOW_EXTRAS": "certbot"}, true, runner))
			cmd.SetIn(strings.NewReader(tc.input))
			cmd.SetArgs([]string{"install", "--extras-only"})
			if _, err := cmd.ExecuteC(); err != nil {
				t.Fatalf("install: %v\n%s\n%s", err, out.String(), stderr.String())
			}
			got := out.String()
			if !strings.Contains(got, "Apply this optional setup?") {
				t.Fatalf("Certbot-only plan was not confirmed\n%s", got)
			}
			if tc.apply {
				if !strings.Contains(got, "Optional apps installed") || strings.Contains(got, "Optional setup cancelled.") {
					t.Fatalf("accepted plan did not install\n%s", got)
				}
				return
			}
			if !strings.Contains(got, "Optional setup cancelled.") || strings.Contains(got, "Optional apps installed") ||
				strings.Contains(got, "Installing Certbot") {
				t.Fatalf("declined plan was applied\n%s", got)
			}
			for _, call := range runner.calls {
				if call.Name == "apt-get" {
					t.Errorf("package operation ran after the plan was declined: %v", call)
				}
			}
		})
	}
}

func TestPrepareInstallWordPressAdminChoice(t *testing.T) {
	for _, test := range []struct {
		name, core, user string
		enable           bool
	}{
		{name: "default skips core setup"},
		{name: "yes enables defaults", core: "Yes", enable: true},
		{name: "explicit user enables setup", core: "n", user: "operator", enable: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			const password = "fixture-private-password"
			settings := map[string]string{
				"MEOW_WP_DOMAIN": "blog.example.com", "MEOW_WP_CORE": test.core, "MEOW_WP_ADMIN_USER": test.user,
				"MEOW_WP_ADMIN_EMAIL": "initial@example.com", "MEOW_WP_ADMIN_PASSWORD": password,
			}
			var out bytes.Buffer
			env := cliEnv{getenv: func(key string) string { return settings[key] }, ui: ui.New(ui.Options{Out: &out})}
			env.prompter = &ui.Prompter{UI: env.ui, Getenv: env.getenv}
			plan, err := env.prepareInstallExtras([]string{"wp"}, nil, "mariadb", false, panelDNSReview{})
			if err != nil {
				t.Fatal(err)
			}
			settings["MEOW_WP_ADMIN_EMAIL"] = "changed@example.com"
			admin := plan[0].wordPressAdmin
			if (admin != nil) != test.enable {
				t.Fatalf("prepared admin presence = %t, want %t", admin != nil, test.enable)
			}
			if admin != nil && (admin.User != test.user || admin.Email != "initial@example.com" || admin.Password != password) {
				t.Fatal("prepared admin did not retain the chosen settings")
			}
			plan.review(env.ui)
			if strings.Contains(out.String(), password) {
				t.Fatal("review exposed the WordPress password")
			}
		})
	}
}

// inputForbidden fails the test when install reads from stdin.
type inputForbidden struct{ t *testing.T }

func (r inputForbidden) Read([]byte) (int, error) {
	r.t.Errorf("install read input during an unattended run")
	return 0, io.EOF
}

func freshInstallRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range map[string]string{
		"proc/meminfo":                          "MemTotal:        2097152 kB\n",
		"etc/os-release":                        "ID=ubuntu\nVERSION_ID=\"24.04\"\n",
		"var/cache/meow-lemp/php.ubuntu24.rows": "8.4|false|2030-12-31|2024-11-21|y\n8.3|false|2030-12-31|2023-11-23|y\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestInstallFlagsSetUnattendedChoices(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{name: "flags only"},
		{name: "flags beat env presets", env: map[string]string{
			"MEOW_YES": "0", "MEOW_INSTALL_PROFILE": "custom", "MEOW_DB_ENGINE": "mariadb", "MEOW_PHP_VERSION": "8.4",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
				if c.Name == "systemctl" && len(c.Args) > 0 && (c.Args[0] == "is-active" || c.Args[0] == "is-enabled") {
					return sys.Result{}, errors.New("inactive")
				}
				if c.Name == "nft" && len(c.Args) > 0 && c.Args[0] == "-j" {
					return sys.Result{Stdout: []byte(`{"nftables":[]}`)}, nil
				}
				return sys.Result{}, nil
			}}
			h := testHost(freshInstallRoot(t), tc.env, true, runner)
			h.LookPath = func(string) (string, error) { return "/usr/bin/jq", nil }
			var out, stderr bytes.Buffer
			cmd := NewRootWith(&out, &stderr, h)
			cmd.SetIn(inputForbidden{t})
			cmd.SetArgs([]string{"install", "--dry-run", "--yes", "--profile", "web", "--db", "none", "--php", "8.3"})
			_, err := cmd.ExecuteC()
			got := out.String()
			if err != nil || !strings.Contains(got, "Database: None") || !strings.Contains(got, "PHP versions: 8.3\n") ||
				!strings.Contains(got, "Install preview complete") {
				t.Fatalf("expected an unattended preview with PHP 8.3 and no database, err=%v\n%s\n%s", err, got, stderr.String())
			}
			if strings.Contains(got, "Apply this install plan") {
				t.Fatalf("--yes still asked for approval:\n%s", got)
			}
		})
	}
}

func TestInstallFlagsRejectUnknownChoices(t *testing.T) {
	for _, tc := range []struct{ args, want []string }{
		{args: []string{"--profile", "server"}, want: []string{`"server"`, "web, panel or custom"}},
		{args: []string{"--db", "postgres"}, want: []string{`"postgres"`, "mariadb, mysql or none"}},
	} {
		runner := &fakeRunner{}
		code, out, stderr := runWith(testHost(freshInstallRoot(t), nil, false, runner), append([]string{"install", "--dry-run"}, tc.args...)...)
		for _, want := range tc.want {
			if code == 0 || !strings.Contains(stderr, want) {
				t.Fatalf("install %v exited %d, want error naming %q\n%s\n%s", tc.args, code, want, out, stderr)
			}
		}
		if len(runner.calls) != 0 || strings.Contains(out, "Set up this server") {
			t.Fatalf("install %v started before rejecting the flag: %v\n%s", tc.args, runner.calls, out)
		}
	}
}

func TestInstallYesFlagReachesStack(t *testing.T) {
	for _, tc := range []struct {
		name               string
		env                map[string]string
		flag               string
		duringRun, restore bool
	}{
		{name: "yes flag", flag: "--yes", duringRun: true, restore: false},
		{name: "explicit no over MEOW_YES", env: map[string]string{"MEOW_YES": "1"}, flag: "--yes=false", duringRun: false, restore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var captured *cliEnv
			var seen []bool
			runner := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
				// The runner is called while install runs, after the flag presets apply.
				if captured != nil {
					seen = append(seen, captured.stack.Certbot().Yes)
				}
				if c.Name == "systemctl" && len(c.Args) > 0 && (c.Args[0] == "is-active" || c.Args[0] == "is-enabled") {
					return sys.Result{}, errors.New("inactive")
				}
				if c.Name == "nft" && len(c.Args) > 0 && c.Args[0] == "-j" {
					return sys.Result{Stdout: []byte(`{"nftables":[]}`)}, nil
				}
				return sys.Result{}, nil
			}}
			h := testHost(freshInstallRoot(t), tc.env, false, runner)
			h.LookPath = func(string) (string, error) { return "/usr/bin/jq", nil }
			h.onOpen = func(e *cliEnv) { captured = e }
			cmd := NewRootWith(io.Discard, io.Discard, h)
			cmd.SetIn(strings.NewReader(""))
			cmd.SetArgs([]string{"install", "--dry-run", tc.flag, "--profile", "web", "--db", "none", "--php", "8.3"})
			_ = cmd.Execute()
			if captured == nil || len(seen) == 0 {
				t.Fatal("install ran no commands to observe the stack through")
			}
			for _, yes := range seen {
				if yes != tc.duringRun {
					t.Fatalf("stack Yes during the run = %v, want %v", yes, tc.duringRun)
				}
			}
			if captured.stack.Certbot().Yes != tc.restore {
				t.Fatalf("stack Yes after the run = %v, want %v", captured.stack.Certbot().Yes, tc.restore)
			}
		})
	}
}

func TestInstallResumeKeepsExplicitDomains(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{name: "recorded domain", want: "old.example.com"},
		{name: "env domain", env: map[string]string{"MEOW_PMA_DOMAIN": "new.example.com"}, want: "new.example.com"},
		{name: "panel domain flag", args: []string{"--panel-domain", "panel-new.example.com"}, want: "panel-new.example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			setupInstalledRoot(t, root)
			apps := []state.PendingApp{{Name: "pma", Domain: "old.example.com"}}
			if tc.name == "panel domain flag" {
				apps = []state.PendingApp{{Name: "panel", Domain: "panel-old.example.com"}}
			}
			if err := writePendingApps(root, apps); err != nil {
				t.Fatal(err)
			}
			code, out, stderr := runWith(testHost(root, tc.env, false, &fakeRunner{}), append([]string{"install", "--resume", "--dry-run"}, tc.args...)...)
			if code != 0 || !strings.Contains(out, " on "+tc.want) || strings.Contains(out, "old.example.com") && tc.want != "old.example.com" {
				t.Fatalf("resume exited %d, want the plan on %s\n%s\n%s", code, tc.want, out, stderr)
			}
		})
	}
}

func TestInstallExtrasOnlyLeavesResumeRecord(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "success"
		if fail {
			name = "failure"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			setupInstalledRoot(t, root)
			record := []state.PendingApp{{Name: "pma", Domain: "pma.example.com"}}
			if err := writePendingApps(root, record); err != nil {
				t.Fatal(err)
			}
			runner := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
				if fail && c.Name == "apt-get" && slices.Contains(c.Args, "certbot") {
					return sys.Result{}, errors.New("fixture package failure")
				}
				return sys.Result{}, nil
			}}
			code, out, stderr := runWith(testHost(root, map[string]string{"MEOW_EXTRAS": "certbot"}, false, runner), "install", "--extras-only")
			if fail != (code != 0) {
				t.Fatalf("extras-only exited %d\n%s\n%s", code, out, stderr)
			}
			if fail && (!strings.Contains(out, "sudo env MEOW_EXTRAS=certbot meow install --extras-only") || strings.Contains(out, "--resume")) {
				t.Fatalf("failure did not print the extras-only retry\n%s", out)
			}
			pending, err := (state.Store{Root: root}).LoadPendingApps()
			if err != nil || !slices.Equal(pending, record) {
				t.Fatalf("pending apps after extras-only = %v, %v; want %v", pending, err, record)
			}
		})
	}
}

func TestInstallResumeRejectsUnknownRecordedApp(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	store := state.Store{Root: root}
	if err := writePendingApps(root, []state.PendingApp{{Name: "nope"}}); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := runWith(testHost(root, nil, false, &fakeRunner{}), "install", "--resume")
	if code == 0 || !strings.Contains(stderr, `unknown app "nope"`) || !strings.Contains(stderr, store.PendingAppsFile()) ||
		!strings.Contains(stderr, "remove it to start fresh") {
		t.Fatalf("resume exited %d without a recovery path\n%s\n%s", code, out, stderr)
	}
}

func TestInstallFlagsRejectCoreChoicesOnExistingStack(t *testing.T) {
	for _, mode := range []string{"--resume", "--extras-only"} {
		for _, choice := range [][]string{{"--profile", "web"}, {"--db", "none"}, {"--php", "8.3"}} {
			root := t.TempDir()
			setupInstalledRoot(t, root)
			runner := &fakeRunner{}
			args := append([]string{"install", mode}, choice...)
			code, out, stderr := runWith(testHost(root, map[string]string{"MEOW_EXTRAS": "certbot"}, false, runner), args...)
			if code == 0 || !strings.Contains(stderr, choice[0]+" cannot be used with "+mode) || len(runner.calls) != 0 {
				t.Fatalf("install %v exited %d after %d commands, want a flag error\n%s\n%s", args, code, len(runner.calls), out, stderr)
			}
		}
		// --yes and --panel-domain still apply to the optional apps.
		root := t.TempDir()
		setupInstalledRoot(t, root)
		code, out, stderr := runWith(testHost(root, map[string]string{"MEOW_EXTRAS": "certbot"}, false, &fakeRunner{}), "install", mode, "--dry-run", "--yes", "--panel-domain", "panel.example.com")
		if code != 0 {
			t.Fatalf("install %s with --yes and --panel-domain exited %d\n%s\n%s", mode, code, out, stderr)
		}
	}
}

func TestInstallExtrasOnlyWithNoAppsSaysSoOnce(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	code, out, stderr := runWith(testHost(root, nil, false, &fakeRunner{}), "install", "--extras-only", "--yes")
	if code != 0 || strings.TrimSpace(out) != "* No optional apps selected" {
		t.Fatalf("extras-only with no apps exited %d, want one line\n%s\n%s", code, out, stderr)
	}
}

func TestInstallResumeDeclineKeepsRecord(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	record := []state.PendingApp{{Name: "certbot"}}
	if err := writePendingApps(root, record); err != nil {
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
	if !strings.Contains(got, "Apply this optional setup?") || !strings.Contains(got, "Optional setup cancelled.") ||
		strings.Contains(got, "Installing Certbot") {
		t.Fatalf("resume did not ask before applying, or applied after a decline\n%s", got)
	}
	for _, call := range runner.calls {
		if call.Name == "apt-get" {
			t.Errorf("package operation ran after the resume was declined: %v", call)
		}
	}
	pending, err := (state.Store{Root: root}).LoadPendingApps()
	if err != nil || !slices.Equal(pending, record) {
		t.Fatalf("pending apps after a declined resume = %v, %v; want %v", pending, err, record)
	}
}

// writePendingApps records apps the way an install does, under its lock.
func writePendingApps(root string, apps []state.PendingApp) error {
	store := state.Store{Root: root}
	ctx, release, err := store.LockInstall(context.Background())
	if err != nil {
		return err
	}
	defer release()
	return store.WritePendingApps(ctx, apps)
}

// probeInstallLock fails the test unless another process's fail-fast install
// lock attempt, made while an optional app installs, finds the lock busy.
func probeInstallLock(t *testing.T, root string) {
	t.Helper()
	_, release, err := state.Store{Root: root}.LockInstall(context.Background())
	if err == nil {
		release()
		t.Error("the install lock was free while an optional app installed")
		return
	}
	if !errors.Is(err, hostlock.ErrBusy) {
		t.Errorf("install lock attempt during an optional app = %v, want busy", err)
	}
}

func TestInstallExtrasAndResumeFailWhileAnotherInstallRuns(t *testing.T) {
	for _, args := range [][]string{{"install", "--extras-only"}, {"install", "--resume"}} {
		t.Run(args[1], func(t *testing.T) {
			root := t.TempDir()
			setupInstalledRoot(t, root)
			if err := writePendingApps(root, []state.PendingApp{{Name: "certbot"}}); err != nil {
				t.Fatal(err)
			}
			store := state.Store{Root: root}
			_, release, err := store.LockInstall(hostlock.WithOp(context.Background(), "meow install"))
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			runner := &fakeRunner{}
			code, out, stderr := runWith(testHost(root, map[string]string{"MEOW_EXTRAS": "certbot"}, false, runner), args...)
			if code == 0 || !strings.Contains(stderr, "another stack installation is in progress (") ||
				!strings.Contains(stderr, `"meow install" (pid `) {
				t.Fatalf("%v exited %d, want a busy error naming the holder\n%s\n%s", args, code, out, stderr)
			}
			for _, call := range runner.calls {
				if call.Name == "apt-get" {
					t.Errorf("%v installed packages while another install ran: %v", args, call)
				}
			}
			if pending, err := store.LoadPendingApps(); err != nil || !slices.Equal(pending, []state.PendingApp{{Name: "certbot"}}) {
				t.Fatalf("pending apps = %v, %v", pending, err)
			}
		})
	}
}

func TestInstallGuidedReviewEditsPanelAndSystemSections(t *testing.T) {
	root := freshInstallRoot(t)
	runner := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		if c.Name == "systemctl" && len(c.Args) > 0 && (c.Args[0] == "is-active" || c.Args[0] == "is-enabled") {
			return sys.Result{}, errors.New("inactive")
		}
		if c.Name == "nft" && len(c.Args) > 0 && c.Args[0] == "-j" {
			return sys.Result{Stdout: []byte(`{"nftables":[]}`)}, nil
		}
		return sys.Result{}, nil
	}}
	// Custom profile with DB none:
	// Initial: nginx stable (1), DB none (3), upgrade skip (1), PHP supported (1), PHP 8.4 (1), optional apps choose (2), panel (5, since wp is omitted without DB).
	// Panel initial: panel.example.com, HTTP (2), admin operator, pass "", basic auth no (n).
	// Review 1: Edit stack settings (5) -> nginx mainline (2), DB none (3), upgrade skip (1).
	// Review 2: Edit panel settings (4) -> panel2.example.com, HTTP (2), admin admin2, pass "", basic auth no (n).
	// Review 3: Preview changes (1).
	input := strings.Join([]string{
		"1", "3", "1", "1", "1", "2", "5",
		"panel.example.com", "2", "operator", "", "n",
		"5", "2", "3", "1",
		"4", "panel2.example.com", "2", "admin2", "", "n",
		"1",
	}, "\n") + "\n"
	h := testHost(root, map[string]string{"MEOW_INSTALL_PROFILE": "custom"}, true, runner)
	h.LookPath = func(string) (string, error) { return "/usr/bin/jq", nil }
	var out, stderr bytes.Buffer
	cmd := NewRootWith(&out, &stderr, h)
	cmd.SetIn(strings.NewReader(input))
	cmd.SetArgs([]string{"install", "--dry-run"})
	if _, err := cmd.ExecuteC(); err != nil {
		t.Fatalf("install: %v\n%s\n%s", err, out.String(), stderr.String())
	}
	got := out.String()
	for _, want := range []string{
		"nginx: mainline track",
		"Control panel on panel2.example.com",
		"Panel admin: admin2 (generate and show after setup)",
		"Install preview complete",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q:\n%s", want, got)
		}
	}
}
