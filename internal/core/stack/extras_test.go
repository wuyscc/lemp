package stack

import (
	"io"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/ui"
)

func envFunc(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func newPrompter(in string, env map[string]string) *ui.Prompter {
	return &ui.Prompter{
		UI:     ui.New(ui.Options{Out: io.Discard, Err: io.Discard}),
		In:     strings.NewReader(in),
		Getenv: envFunc(env),
	}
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
	p := newPrompter("", nil)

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
	p := newPrompter("", env)
	got, err := SelectExtras(p, envFunc(env))
	if err != nil {
		t.Fatalf("SelectExtras failed: %v", err)
	}
	if !slices.Equal(got, []string{"pma", "certbot"}) {
		t.Fatalf("got %v, want [pma certbot]", got)
	}
}

func TestSelectInteractive(t *testing.T) {
	p := newPrompter("n\ny\nn\nn\nn\ny\n", nil)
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
	p := newPrompter("n\ny\nn\nn\nn\n", map[string]string{"MEOW_EDITION": "full"})
	got, err := SelectExtras(p, envFunc(map[string]string{"MEOW_EDITION": "full"}))
	if err != nil {
		t.Fatalf("SelectExtras full edition failed: %v", err)
	}
	if !slices.Equal(got, []string{"composer", "panel"}) {
		t.Fatalf("got %v, want [composer panel]", got)
	}
}

func TestPrepareExtrasPreservesOrderAndDomains(t *testing.T) {
	p := newPrompter("", map[string]string{
		"MEOW_PMA_DOMAIN":     "pma.example.com",
		"MEOW_WP_DOMAIN":      "blog.example.com",
		"MEOW_LARAVEL_DOMAIN": "app.example.com",
		"MEOW_PANEL_DOMAIN":   "panel.example.com",
	})
	prepared, err := PrepareExtras(AllExtras, p)
	if err != nil {
		t.Fatal(err)
	}
	want := []PreparedExtra{
		{Name: "pma", Domain: "pma.example.com"},
		{Name: "composer"},
		{Name: "wp", Domain: "blog.example.com"},
		{Name: "laravel", Domain: "app.example.com"},
		{Name: "certbot"},
		{Name: "panel", Domain: "panel.example.com"},
	}
	if got := prepared.Choices(); !slices.Equal(got, want) {
		t.Fatalf("choices = %v, want %v", got, want)
	}
}

func TestPrepareExtrasDomainRequired(t *testing.T) {
	p := newPrompter("\n", nil)
	_, err := PrepareExtras([]string{"wp"}, p)
	want := "A domain is required for wp (set MEOW_WP_DOMAIN)."
	if err == nil || err.Error() != want {
		t.Fatalf("got err %v, want %q", err, want)
	}
}

func TestPrepareExtrasRejectsInvalidAndConflictingDomains(t *testing.T) {
	for _, test := range []struct {
		name, wp, laravel, want string
	}{
		{"invalid", "bad_domain", "app.example.com", "invalid wp domain"},
		{"duplicate", "APP.example.com", "app.example.com", "conflicts"},
		{"www alias conflict", "www.app.example.com", "app.example.com", "conflicts"},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newPrompter("", map[string]string{
				"MEOW_PMA_DOMAIN": "pma.example.com", "MEOW_WP_DOMAIN": test.wp, "MEOW_LARAVEL_DOMAIN": test.laravel,
			})
			_, err := PrepareExtras([]string{"pma", "wp", "laravel"}, p)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestPreparedExtrasOwnsCapturedDomains(t *testing.T) {
	env := map[string]string{"MEOW_WP_DOMAIN": " Blog.Example.com "}
	p := newPrompter("", env)
	list := []string{"wp"}
	prepared, err := PrepareExtras(list, p)
	if err != nil {
		t.Fatal(err)
	}
	env["MEOW_WP_DOMAIN"] = "changed.example.com"
	list[0] = "pma"
	prepared.Choices()[0].Domain = "changed.example.com"

	want := []PreparedExtra{{Name: "wp", Domain: "blog.example.com"}}
	if got := prepared.Choices(); !slices.Equal(got, want) {
		t.Fatalf("choices = %v, want %v", got, want)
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
