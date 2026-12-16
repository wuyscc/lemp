package cli

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/stack"
	"meow/internal/core/stack/certbot"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/panel"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func TestInstallReviewPreparesPanelPasswordWithoutShowingIt(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"etc/os-release":                        "ID=ubuntu\nVERSION_ID=\"24.04\"\n",
		"var/cache/meow-lemp/php.ubuntu24.rows": "8.4|false|2030-12-31|2024-11-21|y\n8.3|false|2030-12-31|2023-11-23|y\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runner := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		switch c.Name {
		case "uname":
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		case "systemctl":
			if slices.Equal(c.Args, []string{"--version"}) {
				return sys.Result{}, nil
			}
		}
		t.Errorf("planning ran an unexpected command: %v", c)
		return sys.Result{}, errors.New("unexpected command")
	}}
	const password = "sufficient-test-password"
	for _, tc := range []struct {
		name, input, preset, wantPassword, review string
		confirm                                   bool
	}{
		{name: "generate", input: "\n", review: "generate and show after setup"},
		{name: "custom", input: "short\ntypo-first-password\nmismatched-confirmation\n" + password + "\n" + password + "\n",
			wantPassword: password, review: "use supplied password", confirm: true},
		{name: "preset", preset: password, wantPassword: password, review: "use supplied password"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := testHost(root, map[string]string{"MEOW_DB_ENGINE": "none", "MEOW_PANEL_ADMIN_PASS": tc.preset}, true, runner)
			var output bytes.Buffer
			cmd := NewRootWith(&output, &output, host)
			cmd.SetIn(strings.NewReader("\n\npanel.example.com\n2\noperator\n" + tc.input + "1\n"))
			env, err := newCLIEnvWithHost(cmd, host)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := env.stack.EnsureDistro(); err != nil {
				t.Fatal(err)
			}
			plan, err := env.installPlain("Set up this server", false)
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.extras) != 1 || plan.extras[0].panel.AdminPass != tc.wantPassword ||
				!plan.extras[0].panel.AdminPrepared || plan.core.DBEngine != "none" {
				t.Fatal("approved plan did not retain the selected panel, password and database preset")
			}
			transcript := output.String()
			if strings.Contains(transcript, password) || !strings.Contains(transcript, "Panel admin: operator ("+tc.review+")") {
				t.Fatal("review did not safely summarize the password choice")
			}
			if strings.Contains(transcript, "Panel admin password (press Enter") != (tc.preset == "") ||
				strings.Contains(transcript, "Confirm panel admin password") != tc.confirm ||
				strings.Contains(transcript, "passwords do not match") != tc.confirm {
				t.Fatal("installer did not prompt or validate the password as expected")
			}
		})
	}
}

func TestInstallReviewReplaysCompatibleAnswersAfterSectionEdit(t *testing.T) {
	var prompted, submitted []string
	var edited bool
	var reviews int
	r := installReview{
		dry:  true,
		show: func(preparedInstallPlan) { reviews++ },
		prepare: func(present func(ui.Question) ([]string, error), edits installSections) (preparedInstallPlan, error) {
			edited = edits.php
			db := ui.Question{Name: "DB_VERSION", Scope: "mariadb", Section: installSectionSystem, Default: "10.11",
				Options: []ui.Option{{Value: "10.11"}}, OnSubmit: func([]string) { submitted = append(submitted, "db") }}
			version := ui.Question{Name: "PHP_VERSION", Section: installSectionPHP, Default: "8.3", Options: []ui.Option{{Value: "8.3"}}}
			extra := ui.Question{Name: "EXTRA", Scope: "8.3", Section: installSectionExtras, Default: "supported"}
			if edited {
				db.Default = "11.4"
				db.Options = []ui.Option{{Value: "11.4"}}
				version.Default = "8.4"
				version.Options = []ui.Option{{Value: "8.4"}}
				extra.Scope, extra.Default = "8.4", "new-extra"
			}
			for _, q := range []ui.Question{
				{Name: "PANEL_DOMAIN", Section: installSectionPanel, Default: "panel.example.com",
					OnSubmit: func([]string) { submitted = append(submitted, "panel") }},
				db, version, extra,
			} {
				if _, err := present(q); err != nil {
					return preparedInstallPlan{}, err
				}
			}
			return preparedInstallPlan{}, nil
		},
		ask: func(q ui.Question) ([]string, error) {
			if q.Name == "" {
				if q.Default != "apply" || q.Options[0].Label != "Preview changes" {
					t.Fatalf("unexpected review question: %+v", q)
				}
				for _, o := range q.Options {
					if o.Value == "dns" {
						t.Fatal("DNS check is offered without a panel needing a certificate")
					}
				}
				if edited {
					return []string{"apply"}, nil
				}
				return []string{installSectionPHP}, nil
			}
			prompted = append(prompted, q.Name+"="+q.Default)
			if q.Name == "EXTRA" && !edited {
				return []string{"old-extra"}, nil
			}
			return []string{q.Default}, nil
		},
	}
	if _, err := r.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"PANEL_DOMAIN=panel.example.com", "DB_VERSION=10.11", "PHP_VERSION=8.3", "EXTRA=supported", "DB_VERSION=11.4", "PHP_VERSION=8.4", "EXTRA=new-extra"}
	if !slices.Equal(prompted, want) || !slices.Equal(submitted, []string{"panel", "db", "db"}) || reviews != 2 {
		t.Fatalf("asked %v, submitted %v, displayed %d reviews", prompted, submitted, reviews)
	}
}

func TestInstallReviewCancelsBeforeAnotherQuestionOrReview(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := installReview{
		prepare: func(present func(ui.Question) ([]string, error), _ installSections) (preparedInstallPlan, error) {
			_, err := present(ui.Question{Name: "PROFILE", OnSubmit: func([]string) { t.Fatal("submitted after cancellation") }})
			return preparedInstallPlan{}, err
		},
		ask: func(ui.Question) ([]string, error) {
			cancel()
			return []string{"panel"}, nil
		},
		show: func(preparedInstallPlan) { t.Fatal("review displayed after cancellation") },
	}
	if _, err := r.run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled review returned %v", err)
	}
}

func TestInstallReviewKeepsRefreshedDNSAcrossPlanEdits(t *testing.T) {
	const domain = "panel.example.com"
	public := panel.InstallOptions{Domain: "http.example.com", HTTP: true}
	manager := panel.Manager{Layout: nginx.At(t.TempDir())}
	publicAccess, err := manager.PlanAccess(public)
	if err != nil {
		t.Fatal(err)
	}
	original := preparedInstallPlan{editable: true, extras: preparedInstallExtras{
		{name: "panel", panel: &preparedPanel{
			InstallOptions: panel.InstallOptions{Domain: domain, AdminPass: "private-password", DeferHTTPS: true},
		}},
		{name: "panel", panel: &preparedPanel{
			InstallOptions: public, access: publicAccess,
		}},
	}}
	var plans, checks, reviews int
	r := installReview{
		prepare: func(func(ui.Question) ([]string, error), installSections) (preparedInstallPlan, error) {
			plans++
			return original, nil
		},
		ask: func(q ui.Question) ([]string, error) {
			dns := slices.ContainsFunc(q.Options, func(o ui.Option) bool { return o.Value == "dns" })
			if !dns {
				t.Fatal("review has no DNS action for panel needing a certificate")
			}
			switch reviews {
			case 1:
				return []string{"dns"}, nil
			case 2:
				if plans != 1 {
					t.Fatal("DNS refresh restarted the planner")
				}
				return []string{"php"}, nil
			default:
				return []string{"apply"}, nil
			}
		},
		show: func(preparedInstallPlan) { reviews++ },
		dns: installPanelDNS{lookup: func(_ context.Context, name string) certbot.DNSPreflight {
			checks++
			if name != domain {
				t.Fatalf("unexpected DNS check for %s", name)
			}
			return certbot.DNSPreflight{Problems: []string{"A record differs"}}
		}},
	}
	plan, err := r.run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if plans != 2 || checks != 1 || reviews != 3 || plan.extras[0].panel.dns == nil ||
		original.extras[0].panel.dns != nil || plan.extras[0].panel.AdminPass != "private-password" ||
		!plan.extras[0].panel.DeferHTTPS {
		t.Fatal("DNS refresh did not survive the edit or changed the prepared settings")
	}
}

type installReviewTransport func(*http.Request) (*http.Response, error)

func (f installReviewTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestInstallReviewShowsProgressBeforeBlockingRepositoryCheck(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=debian\nVERSION_ID=13\nVERSION_CODENAME=trixie\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		if c.Name == "uname" {
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		}
		if c.Name == "systemctl" && slices.Equal(c.Args, []string{"--version"}) {
			return sys.Result{}, nil
		}
		t.Fatalf("unexpected command while checking repositories: %v", c)
		return sys.Result{}, nil
	}}
	host := testHost(root, nil, true, runner)
	var output bytes.Buffer
	cmd := NewRootWith(&output, &output, host)
	cmd.SetIn(strings.NewReader("\n\n"))
	env, err := newCLIEnvWithHost(cmd, host)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.ctx = ctx
	var checked bool
	env.stack = stack.New(stack.Options{
		Root: root, Runner: runner, UI: env.ui, Getenv: host.Getenv,
		HTTP: &http.Client{Transport: installReviewTransport(func(req *http.Request) (*http.Response, error) {
			checked = true
			if !strings.HasSuffix(req.URL.Path, "/mariadb.json") {
				t.Fatalf("expected MariaDB version discovery first, got %s", req.URL.Path)
			}
			if got := output.String(); !strings.Contains(got, "Checking MariaDB versions and package availability") {
				t.Errorf("installer went quiet after profile selection while waiting on metadata:\n%s", got)
			}
			cancel()
			return nil, req.Context().Err()
		})},
	})
	if _, err := env.stack.EnsureDistro(); err != nil {
		t.Fatal(err)
	}
	if _, err := env.installPlain("Set up this server", false); !errors.Is(err, ui.ErrPromptCancelled) {
		t.Fatalf("expected cancelling the repository check to close the review, got %v", err)
	}
	if !checked {
		t.Fatal("installer did not reach repository discovery")
	}
}
