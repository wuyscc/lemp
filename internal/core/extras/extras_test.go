package extras

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/prompt"
	"meow/internal/core/ui"
)

func envFunc(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func newPrompter(in string, env map[string]string) (*prompt.Prompter, *ui.UI, *bytes.Buffer) {
	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out})
	p := &prompt.Prompter{
		UI:     u,
		In:     strings.NewReader(in),
		Getenv: envFunc(env),
	}
	return p, u, &out
}

func TestParse(t *testing.T) {
	got, err := Parse("pma,Composer, wp")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	want := []string{"pma", "composer", "wp"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	empty, err := Parse("")
	if err != nil || len(empty) != 0 {
		t.Fatalf("Parse empty: got %v, %v", empty, err)
	}

	_, err = Parse("pma,bogus")
	wantErr := "Unknown extra 'bogus'. Choose from: pma composer wp laravel certbot panel"
	if err == nil || err.Error() != wantErr {
		t.Fatalf("got err %v, want %q", err, wantErr)
	}
}

func TestSelectPresetAndYes(t *testing.T) {
	p, _, _ := newPrompter("", nil)

	got, err := Select(p, envFunc(map[string]string{
		"MEOW_YES":    "1",
		"MEOW_EXTRAS": "pma,panel",
	}))
	if err != nil {
		t.Fatalf("Select preset failed: %v", err)
	}
	if !slices.Equal(got, []string{"pma", "panel"}) {
		t.Fatalf("got %v, want [pma panel]", got)
	}

	_, err = Select(p, envFunc(map[string]string{
		"MEOW_YES":    "1",
		"MEOW_EXTRAS": "nope",
	}))
	if err == nil || !strings.Contains(err.Error(), "Unknown extra 'nope'") {
		t.Fatalf("expected unknown extra error, got %v", err)
	}

	got, err = Select(p, envFunc(map[string]string{"MEOW_YES": "1"}))
	if err != nil {
		t.Fatalf("Select yes failed: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected empty slice under MEOW_YES=1 without preset, got %v", got)
	}
}

func TestSelectPerPromptAnswers(t *testing.T) {
	env := map[string]string{
		"MEOW_YES":            "0",
		"MEOW_EXTRA_PMA":      "y",
		"MEOW_EXTRA_COMPOSER": "n",
		"MEOW_EXTRA_WP":       "n",
		"MEOW_EXTRA_LARAVEL":  "n",
		"MEOW_EXTRA_CERTBOT":  "y",
		"MEOW_EXTRA_PANEL":    "n",
	}
	p, _, _ := newPrompter("", env)
	got, err := Select(p, envFunc(env))
	if err != nil {
		t.Fatalf("Select failed: %v", err)
	}
	if !slices.Equal(got, []string{"pma", "certbot"}) {
		t.Fatalf("got %v, want [pma certbot]", got)
	}
}

func TestSelectInteractive(t *testing.T) {
	p, _, _ := newPrompter("n\ny\nn\nn\nn\ny\n", nil)
	got, err := Select(p, nil)
	if err != nil {
		t.Fatalf("Select interactive failed: %v", err)
	}
	if !slices.Equal(got, []string{"composer", "panel"}) {
		t.Fatalf("got %v, want [composer panel]", got)
	}
}

func TestRunAllExtras(t *testing.T) {
	env := map[string]string{
		"MEOW_WP_DOMAIN":      "blog.example.com",
		"MEOW_LARAVEL_DOMAIN": "app.example.com",
		"MEOW_PANEL_DOMAIN":   "panel.example.com",
	}
	p, u, out := newPrompter("", env)
	var called []string
	hooks := Hooks{
		UI:       u,
		Prompter: p,
		PMA: func(context.Context) error {
			called = append(called, "pma")
			return nil
		},
		Composer: func(context.Context) error {
			called = append(called, "composer")
			return nil
		},
		Certbot: func(context.Context) error {
			called = append(called, "certbot")
			return nil
		},
		WP: func(_ context.Context, d string) error {
			called = append(called, "wp:"+d)
			return nil
		},
		Laravel: func(_ context.Context, d string) error {
			called = append(called, "laravel:"+d)
			return nil
		},
		Panel: func(_ context.Context, d string) error {
			called = append(called, "panel:"+d)
			return nil
		},
	}

	if err := Run(context.Background(), All, hooks); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	want := []string{
		"pma",
		"composer",
		"wp:blog.example.com",
		"laravel:app.example.com",
		"certbot",
		"panel:panel.example.com",
	}
	if !slices.Equal(called, want) {
		t.Fatalf("called %v, want %v", called, want)
	}
	for _, x := range All {
		if !strings.Contains(out.String(), "Extra: "+x) {
			t.Errorf("missing title for %s in output:\n%s", x, out.String())
		}
	}
}

func TestRunDomainRequired(t *testing.T) {
	p, u, _ := newPrompter("\n", nil)
	err := Run(context.Background(), []string{"wp"}, Hooks{
		UI:       u,
		Prompter: p,
		WP:       func(context.Context, string) error { return nil },
	})
	want := "A domain is required for wp (set MEOW_WP_DOMAIN)."
	if err == nil || err.Error() != want {
		t.Fatalf("got err %v, want %q", err, want)
	}
}

func TestRunDryRunCertbotAndErrors(t *testing.T) {
	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out, DryRun: true})
	certbotCalled := false
	err := Run(context.Background(), []string{"certbot"}, Hooks{
		UI: u,
		Certbot: func(context.Context) error {
			certbotCalled = true
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Run dry-run certbot failed: %v", err)
	}
	if certbotCalled {
		t.Fatal("expected Certbot hook to be skipped in dry-run")
	}
	if !strings.Contains(out.String(), "[dry-run] install certbot") {
		t.Fatalf("expected dry-run message, got %q", out.String())
	}

	hookErr := errors.New("boom")
	if err := Run(context.Background(), []string{"pma"}, Hooks{
		PMA: func(context.Context) error { return hookErr },
	}); !errors.Is(err, hookErr) {
		t.Fatalf("expected hook error, got %v", err)
	}

	if err := Run(context.Background(), []string{"bogus"}, Hooks{}); err == nil || !strings.Contains(err.Error(), "Unknown extra 'bogus'") {
		t.Fatalf("expected unknown extra error, got %v", err)
	}
}
