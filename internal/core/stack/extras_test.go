package stack

import (
	"slices"
	"strings"
	"testing"
)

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

func TestValidateExtraDomain(t *testing.T) {
	got, err := ValidateExtraDomain("wp", " Blog.Example.com ", []ExtraDomain{
		{Name: "pma", Domain: "pma.example.com"},
	})
	if err != nil {
		t.Fatalf("ValidateExtraDomain failed: %v", err)
	}
	if got != "blog.example.com" {
		t.Fatalf("got %q, want blog.example.com", got)
	}

	for _, tc := range []struct {
		name   string
		app    string
		raw    string
		others []ExtraDomain
		want   string
	}{
		{"invalid", "wp", "bad_domain", nil, "valid domain"},
		{"duplicate", "wp", "APP.example.com", []ExtraDomain{{Name: "laravel", Domain: "app.example.com"}}, "conflicts"},
		{"www alias conflict", "pma", "www.app.example.com", []ExtraDomain{{Name: "laravel", Domain: "app.example.com"}}, "conflicts"},
		{"reverse www alias conflict", "wp", "app.example.com", []ExtraDomain{{Name: "pma", Domain: "www.app.example.com"}}, "conflicts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateExtraDomain(tc.app, tc.raw, tc.others)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}

	// Updating the same app's domain does not conflict with itself.
	got, err = ValidateExtraDomain("panel", " PANEL.Example.COM ", []ExtraDomain{
		{Name: "panel", Domain: "old.example.com"},
		{Name: "wp", Domain: "blog.example.com"},
	})
	if err != nil || got != "panel.example.com" {
		t.Fatalf("ValidateExtraDomain self-update = (%q, %v), want (panel.example.com, nil)", got, err)
	}
	if _, err := ValidateExtraDomain("panel", "www.blog.example.com", []ExtraDomain{
		{Name: "panel", Domain: "old.example.com"},
		{Name: "wp", Domain: "blog.example.com"},
	}); err == nil {
		t.Fatal("edited panel domain collided with a WordPress alias")
	}
}
