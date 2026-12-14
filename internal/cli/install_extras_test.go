package cli

import (
	"io"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/stack"
	"meow/internal/core/stack/wp"
	"meow/internal/core/state"
	"meow/internal/core/ui"
)

func answersFrom(env map[string]string, saved *state.PendingApp) installAnswers {
	return installAnswers{getenv: func(key string) string { return env[key] }, saved: saved}
}

func answer(t *testing.T, name string, a installAnswers) preparedInstallExtra {
	t.Helper()
	extra := preparedInstallExtra{name: name}
	if fn := installApps[name].answer; fn != nil {
		if err := fn(a, &extraPrep{}, &extra); err != nil {
			t.Fatal(err)
		}
	}
	return extra
}

func TestInstallAppAnswersPreferEnvThenRecord(t *testing.T) {
	recorded := &state.PendingApp{Name: "wp", WordPress: &state.PendingWordPress{Core: true, AdminUser: "rec", AdminEmail: "rec@example.com", Title: "Rec"}}
	tests := []struct {
		name  string
		env   map[string]string
		saved *state.PendingApp
		want  *wp.AdminOptions
	}{
		{"nothing answers", nil, nil, nil},
		{"record answers", nil, recorded, &wp.AdminOptions{User: "rec", Email: "rec@example.com", Title: "Rec"}},
		{"env wins per field", map[string]string{"MEOW_WP_ADMIN_USER": "env", "MEOW_WP_ADMIN_PASSWORD": "pw"}, recorded,
			&wp.AdminOptions{User: "env", Email: "rec@example.com", Title: "Rec", Password: "pw"}},
		{"env decline drops the recorded account", map[string]string{"MEOW_WP_CORE": "n"}, recorded, nil},
		{"env decline keeps an env user", map[string]string{"MEOW_WP_CORE": "n", "MEOW_WP_ADMIN_USER": "env"}, recorded, &wp.AdminOptions{User: "env"}},
		{"recorded decline", nil, &state.PendingApp{Name: "wp", WordPress: &state.PendingWordPress{}}, nil},
		{"env core with no record", map[string]string{"MEOW_WP_CORE": "yes"}, nil, &wp.AdminOptions{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := answer(t, "wp", answersFrom(tt.env, tt.saved)).wordPressAdmin
			if (got == nil) != (tt.want == nil) || (got != nil && *got != *tt.want) {
				t.Fatalf("admin = %+v, want %+v", got, tt.want)
			}
		})
	}

	yes, no := true, false
	for _, tt := range []struct {
		env   map[string]string
		saved *bool
		want  bool
	}{{nil, nil, false}, {nil, &yes, true}, {nil, &no, false}, {map[string]string{"MEOW_LARAVEL_CRON": "n"}, &yes, false}, {map[string]string{"MEOW_LARAVEL_CRON": "y"}, &no, true}} {
		got := answer(t, "laravel", answersFrom(tt.env, &state.PendingApp{Name: "laravel", LaravelScheduler: tt.saved})).laravelScheduler
		if got != tt.want {
			t.Errorf("scheduler with env %v and record %v = %v, want %v", tt.env, tt.saved, got, tt.want)
		}
	}
}

func TestInstallAppRecordsRoundTripThroughAnswers(t *testing.T) {
	plan := preparedInstallExtras{
		{name: "wp", siteDomain: "blog.example.com", wordPressAdmin: &wp.AdminOptions{User: "ed", Email: "ed@example.com", Title: "Blog", Password: "secret"}},
		{name: "laravel", siteDomain: "app.example.com", laravelScheduler: true},
		{name: "composer"},
	}
	records := pendingAppRecords(plan)
	if len(records) != 3 || records[2].WordPress != nil || records[2].LaravelScheduler != nil || records[0].Domain != "blog.example.com" {
		t.Fatalf("records = %+v", records)
	}
	again := answer(t, "wp", answersFrom(nil, &records[0])).wordPressAdmin
	if again == nil || again.User != "ed" || again.Email != "ed@example.com" || again.Title != "Blog" || again.Password != "" {
		t.Fatalf("admin from the record = %+v; want the choices without the password", again)
	}
	if !answer(t, "laravel", answersFrom(nil, &records[1])).laravelScheduler {
		t.Fatal("the recorded scheduler choice was lost")
	}
}

func TestEveryOptionalAppCanInstall(t *testing.T) {
	for _, name := range []string{"pma", "composer", "wp", "laravel", "certbot", "panel"} {
		if installApps[name].install == nil {
			t.Errorf("optional app %q has no install", name)
		}
	}
}

func newExtrasTestEnv(in string, env map[string]string) *cliEnv {
	getenv := func(k string) string { return env[k] }
	u := ui.New(ui.Options{Out: io.Discard, Err: io.Discard})
	p := &ui.Prompter{UI: u, In: strings.NewReader(in), Getenv: getenv}
	return &cliEnv{ui: u, prompter: p, getenv: getenv}
}

func TestSelectInstallExtrasOnlyModes(t *testing.T) {
	t.Run("preset and yes", func(t *testing.T) {
		e := newExtrasTestEnv("", map[string]string{"MEOW_YES": "1", "MEOW_EXTRAS": "pma,panel"})
		got, err := e.selectInstallExtras(installExtrasSelection{hasDB: true, extrasOnly: true})
		if err != nil || !slices.Equal(got, []string{"pma", "panel"}) {
			t.Fatalf("got (%v, %v), want [pma panel]", got, err)
		}

		e = newExtrasTestEnv("", map[string]string{"MEOW_YES": "1", "MEOW_EXTRAS": "nope"})
		if _, err := e.selectInstallExtras(installExtrasSelection{hasDB: true, extrasOnly: true}); err == nil || !strings.Contains(err.Error(), "Unknown extra 'nope'") {
			t.Fatalf("expected unknown extra error, got %v", err)
		}

		e = newExtrasTestEnv("", map[string]string{"MEOW_YES": "1"})
		got, err = e.selectInstallExtras(installExtrasSelection{hasDB: true, extrasOnly: true})
		if err != nil || len(got) != 0 {
			t.Fatalf("got (%v, %v), want empty", got, err)
		}
	})

	t.Run("per-prompt env vars", func(t *testing.T) {
		e := newExtrasTestEnv("", map[string]string{
			"MEOW_YES":            "0",
			"MEOW_EXTRA_PMA":      "y",
			"MEOW_EXTRA_COMPOSER": "n",
			"MEOW_EXTRA_WP":       "n",
			"MEOW_EXTRA_LARAVEL":  "n",
			"MEOW_EXTRA_CERTBOT":  "y",
			"MEOW_EXTRA_PANEL":    "n",
		})
		got, err := e.selectInstallExtras(installExtrasSelection{hasDB: true, extrasOnly: true})
		if err != nil || !slices.Equal(got, []string{"pma", "certbot"}) {
			t.Fatalf("got (%v, %v), want [pma certbot]", got, err)
		}
	})

	t.Run("interactive with db", func(t *testing.T) {
		e := newExtrasTestEnv("n\ny\nn\nn\nn\ny\n", nil)
		got, err := e.selectInstallExtras(installExtrasSelection{hasDB: true, extrasOnly: true})
		if err != nil || !slices.Equal(got, []string{"composer", "panel"}) {
			t.Fatalf("got (%v, %v), want [composer panel]", got, err)
		}
	})

	t.Run("interactive without db hides wp", func(t *testing.T) {
		// Only 5 answers: pma, composer, laravel, certbot, panel (wp is hidden).
		e := newExtrasTestEnv("n\ny\nn\ny\nn\n", nil)
		got, err := e.selectInstallExtras(installExtrasSelection{hasDB: false, extrasOnly: true})
		if err != nil || !slices.Equal(got, []string{"composer", "certbot"}) {
			t.Fatalf("got (%v, %v), want [composer certbot]", got, err)
		}
	})

	t.Run("full edition skips panel prompt", func(t *testing.T) {
		e := newExtrasTestEnv("n\ny\nn\nn\nn\n", map[string]string{"MEOW_EDITION": "full"})
		got, err := e.selectInstallExtras(installExtrasSelection{hasDB: true, extrasOnly: true})
		if err != nil || !slices.Equal(got, []string{"composer", "panel"}) {
			t.Fatalf("got (%v, %v), want [composer panel]", got, err)
		}
	})
}

func TestPrepareExtraDomains(t *testing.T) {
	p := newExtrasTestEnv("", map[string]string{
		"MEOW_PMA_DOMAIN":     "pma.example.com",
		"MEOW_WP_DOMAIN":      "blog.example.com",
		"MEOW_LARAVEL_DOMAIN": "app.example.com",
		"MEOW_PANEL_DOMAIN":   "panel.example.com",
	}).prompter
	got, err := prepareExtraDomains(stack.AllExtras, nil, p)
	if err != nil {
		t.Fatal(err)
	}
	want := []stack.ExtraDomain{
		{Name: "pma", Domain: "pma.example.com"},
		{Name: "composer"},
		{Name: "wp", Domain: "blog.example.com"},
		{Name: "laravel", Domain: "app.example.com"},
		{Name: "certbot"},
		{Name: "panel", Domain: "panel.example.com"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("choices = %+v, want %+v", got, want)
	}

	pRequired := newExtrasTestEnv("\n", nil).prompter
	if _, err := prepareExtraDomains([]string{"wp"}, nil, pRequired); err == nil || err.Error() != "a domain is required for wp (set MEOW_WP_DOMAIN)" {
		t.Fatalf("got err %v", err)
	}

	saved := map[string]string{"wp": "blog.example.com", "pma": "db.example.com", "composer": "ignored.example.com"}
	got, err = prepareExtraDomains([]string{"wp", "composer", "pma"}, saved, newExtrasTestEnv("", nil).prompter)
	if err != nil {
		t.Fatal(err)
	}
	wantSaved := []stack.ExtraDomain{{Name: "wp", Domain: "blog.example.com"}, {Name: "composer"}, {Name: "pma", Domain: "db.example.com"}}
	if !slices.Equal(got, wantSaved) {
		t.Fatalf("saved choices = %+v, want %+v", got, wantSaved)
	}

	got, err = prepareExtraDomains([]string{"wp"}, saved, newExtrasTestEnv("", map[string]string{"MEOW_WP_DOMAIN": "new.example.com"}).prompter)
	if err != nil || got[0].Domain != "new.example.com" {
		t.Fatalf("env override = %+v, %v", got, err)
	}
}
