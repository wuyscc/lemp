package cli

import (
	"testing"

	"meow/internal/core/stack/wp"
	"meow/internal/core/state"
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
