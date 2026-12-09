package stack

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/ui"
)

func envFunc(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func newPrompter(in string, env map[string]string) (*ui.Prompter, *ui.UI, *bytes.Buffer) {
	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out})
	p := &ui.Prompter{
		UI:     u,
		In:     strings.NewReader(in),
		Getenv: envFunc(env),
	}
	return p, u, &out
}

func TestParse(t *testing.T) {
	got, err := ParseExtras("pma,Composer, wp")
	if err != nil {
		t.Fatalf("ParseExtras failed: %v", err)
	}
	want := []string{"pma", "composer", "wp"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	empty, err := ParseExtras("")
	if err != nil || len(empty) != 0 {
		t.Fatalf("ParseExtras empty: got %v, %v", empty, err)
	}

	_, err = ParseExtras("pma,bogus")
	wantErr := "Unknown extra 'bogus'. Choose from: pma composer wp laravel certbot panel"
	if err == nil || err.Error() != wantErr {
		t.Fatalf("got err %v, want %q", err, wantErr)
	}
}

func TestSelectPresetAndYes(t *testing.T) {
	p, _, _ := newPrompter("", nil)

	got, err := SelectExtras(p, envFunc(map[string]string{
		"MEOW_YES":    "1",
		"MEOW_EXTRAS": "pma,panel",
	}))
	if err != nil {
		t.Fatalf("SelectExtras preset failed: %v", err)
	}
	if !slices.Equal(got, []string{"pma", "panel"}) {
		t.Fatalf("got %v, want [pma panel]", got)
	}

	_, err = SelectExtras(p, envFunc(map[string]string{
		"MEOW_YES":    "1",
		"MEOW_EXTRAS": "nope",
	}))
	if err == nil || !strings.Contains(err.Error(), "Unknown extra 'nope'") {
		t.Fatalf("expected unknown extra error, got %v", err)
	}

	got, err = SelectExtras(p, envFunc(map[string]string{"MEOW_YES": "1"}))
	if err != nil {
		t.Fatalf("SelectExtras yes failed: %v", err)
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
	got, err := SelectExtras(p, envFunc(env))
	if err != nil {
		t.Fatalf("SelectExtras failed: %v", err)
	}
	if !slices.Equal(got, []string{"pma", "certbot"}) {
		t.Fatalf("got %v, want [pma certbot]", got)
	}
}

func TestSelectInteractive(t *testing.T) {
	p, _, _ := newPrompter("n\ny\nn\nn\nn\ny\n", nil)
	got, err := SelectExtras(p, nil)
	if err != nil {
		t.Fatalf("SelectExtras interactive failed: %v", err)
	}
	if !slices.Equal(got, []string{"composer", "panel"}) {
		t.Fatalf("got %v, want [composer panel]", got)
	}
}

func TestSelectFullEditionSkipsPanelPrompt(t *testing.T) {
	// Only 5 answers needed because panel is auto-selected under MEOW_EDITION=full.
	p, _, _ := newPrompter("n\ny\nn\nn\nn\n", map[string]string{"MEOW_EDITION": "full"})
	got, err := SelectExtras(p, envFunc(map[string]string{"MEOW_EDITION": "full"}))
	if err != nil {
		t.Fatalf("SelectExtras full edition failed: %v", err)
	}
	if !slices.Equal(got, []string{"composer", "panel"}) {
		t.Fatalf("got %v, want [composer panel]", got)
	}
}

type fakeTarget struct {
	called []string
	err    error
}

func (f *fakeTarget) InstallPMA(_ context.Context, domain string) error {
	f.called = append(f.called, "pma:"+domain)
	return f.err
}

func (f *fakeTarget) InstallComposer(_ context.Context, phpVer string) error {
	f.called = append(f.called, "composer:"+phpVer)
	return f.err
}

func (f *fakeTarget) InstallCertbot(context.Context) error {
	f.called = append(f.called, "certbot")
	return f.err
}

func (f *fakeTarget) InstallWP(_ context.Context, domain, phpVer string) error {
	f.called = append(f.called, "wp:"+domain+":"+phpVer)
	return f.err
}

func (f *fakeTarget) InstallLaravel(_ context.Context, domain, phpVer string) error {
	f.called = append(f.called, "laravel:"+domain+":"+phpVer)
	return f.err
}

func (f *fakeTarget) InstallPanel(_ context.Context, domain string) error {
	f.called = append(f.called, "panel:"+domain)
	return f.err
}

func TestRunAllExtras(t *testing.T) {
	env := map[string]string{
		"MEOW_PMA_DOMAIN":     "pma.example.com",
		"MEOW_WP_DOMAIN":      "blog.example.com",
		"MEOW_LARAVEL_DOMAIN": "app.example.com",
		"MEOW_PANEL_DOMAIN":   "panel.example.com",
	}
	p, u, out := newPrompter("", env)
	target := &fakeTarget{}

	if err := RunExtras(context.Background(), AllExtras, "8.3", u, p, target); err != nil {
		t.Fatalf("RunExtras failed: %v", err)
	}
	want := []string{
		"pma:pma.example.com",
		"composer:8.3",
		"wp:blog.example.com:8.3",
		"laravel:app.example.com:8.3",
		"certbot",
		"panel:panel.example.com",
	}
	if !slices.Equal(target.called, want) {
		t.Fatalf("called %v, want %v", target.called, want)
	}
	for _, x := range AllExtras {
		if !strings.Contains(out.String(), "Installing "+ExtraLabel(x)) {
			t.Errorf("missing title for %s in output:\n%s", x, out.String())
		}
	}
}

func TestRunDomainRequired(t *testing.T) {
	p, u, _ := newPrompter("\n", nil)
	err := RunExtras(context.Background(), []string{"wp"}, "8.3", u, p, &fakeTarget{})
	want := "A domain is required for wp (set MEOW_WP_DOMAIN)."
	if err == nil || err.Error() != want {
		t.Fatalf("got err %v, want %q", err, want)
	}
}

func TestRunDryRunCertbotAndErrors(t *testing.T) {
	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out, DryRun: true})
	target := &fakeTarget{}
	err := RunExtras(context.Background(), []string{"certbot"}, "8.3", u, nil, target)
	if err != nil {
		t.Fatalf("RunExtras dry-run certbot failed: %v", err)
	}
	if len(target.called) != 0 {
		t.Fatalf("expected Certbot target to be skipped in dry-run, got %v", target.called)
	}
	if !strings.Contains(out.String(), "[dry-run] install certbot") {
		t.Fatalf("expected dry-run message, got %q", out.String())
	}

	hookErr := errors.New("boom")
	if err := RunExtras(context.Background(), []string{"composer"}, "8.3", nil, nil, &fakeTarget{err: hookErr}); !errors.Is(err, hookErr) {
		t.Fatalf("expected target error, got %v", err)
	}

	if err := RunExtras(context.Background(), []string{"bogus"}, "8.3", nil, nil, nil); err == nil || !strings.Contains(err.Error(), "Unknown extra 'bogus'") {
		t.Fatalf("expected unknown extra error, got %v", err)
	}
}

func TestRunExtrasValidatesAllDomainsBeforeExecuting(t *testing.T) {
	tests := []struct {
		name    string
		domains map[string]string
	}{
		{"invalid", map[string]string{"MEOW_WP_DOMAIN": "bad_domain", "MEOW_LARAVEL_DOMAIN": "app.example.com"}},
		{"duplicate", map[string]string{"MEOW_WP_DOMAIN": "APP.example.com", "MEOW_LARAVEL_DOMAIN": "app.example.com"}},
		{"www alias conflict", map[string]string{"MEOW_WP_DOMAIN": "www.app.example.com", "MEOW_LARAVEL_DOMAIN": "app.example.com"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, u, _ := newPrompter("", tt.domains)
			target := &fakeTarget{}
			err := RunExtras(context.Background(), []string{"pma", "wp", "laravel"}, "8.3", u, p, target)
			if err == nil || len(target.called) != 0 {
				t.Fatalf("called %v with error %v, want preflight error without any installs", target.called, err)
			}
		})
	}
}

func TestPreparedExtrasRunsCapturedChoices(t *testing.T) {
	env := map[string]string{"MEOW_WP_DOMAIN": " Blog.Example.com "}
	p, u, _ := newPrompter("", env)
	list := []string{"wp"}
	prepared, err := PrepareExtras(list, p)
	if err != nil {
		t.Fatal(err)
	}
	env["MEOW_WP_DOMAIN"] = "changed.example.com"
	list[0] = "pma"
	choices := prepared.Choices()
	if !slices.Equal(choices, []PreparedExtra{{Name: "wp", Domain: "blog.example.com"}}) {
		t.Fatalf("unexpected choices %v", choices)
	}
	choices[0].Domain = "changed.example.com"

	cause := errors.New("install failed")
	target := &fakeTarget{err: cause}
	err = prepared.Run(context.Background(), "8.3", u, target)
	if !slices.Equal(target.called, []string{"wp:blog.example.com:8.3"}) {
		t.Fatalf("unexpected installs %v", target.called)
	}
	var failure *ExtraFailure
	if !errors.As(err, &failure) || failure.Extra != "wp" || failure.Domain != "blog.example.com" || !errors.Is(err, cause) {
		t.Fatalf("got %v, want installation failure for wp at blog.example.com wrapping %v", err, cause)
	}
}
func TestPreparedExtrasWithPanelDomainKeepsOriginalAndChecksAliases(t *testing.T) {
	choices := PreparedExtras{choices: []PreparedExtra{
		{Name: "panel", Domain: "old.example.com"},
		{Name: "wp", Domain: "blog.example.com"},
	}}
	if _, err := choices.WithPanelDomain("old.example.com", "www.blog.example.com"); err == nil {
		t.Fatal("edited panel domain collided with a WordPress alias")
	}
	updated, err := choices.WithPanelDomain("old.example.com", " PANEL.Example.COM ")
	if err != nil {
		t.Fatal(err)
	}
	if updated.Choices()[0].Domain != "panel.example.com" || choices.Choices()[0].Domain != "old.example.com" {
		t.Fatalf("edited choices = %v, original = %v", updated.Choices(), choices.Choices())
	}
}
