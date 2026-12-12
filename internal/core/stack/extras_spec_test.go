package stack

import (
	"slices"
	"strings"
	"testing"
)

func TestExtraSpecsDescribeEveryApp(t *testing.T) {
	for _, name := range AllExtras {
		spec, ok := extraSpecOf(name)
		if !ok || spec.label == "" || spec.prompt == "" || spec.installed == nil {
			t.Errorf("extra %q has an incomplete description: %+v", name, spec)
		}
		if ExtraLabel(name) != spec.label {
			t.Errorf("ExtraLabel(%q) = %q, want %q", name, ExtraLabel(name), spec.label)
		}
	}
	if ExtraLabel("other") != "other" {
		t.Errorf("an unknown extra keeps its name as its label")
	}
	want := map[string]bool{"pma": true, "wp": true, "laravel": true, "panel": true}
	for _, name := range AllExtras {
		if ExtraHasDomain(name) != want[name] {
			t.Errorf("ExtraHasDomain(%q) = %v", name, !want[name])
		}
	}
	if _, err := (&Stack{}).ExtraInstalled("bogus", ""); err == nil || !strings.Contains(err.Error(), "Unknown extra 'bogus'") {
		t.Errorf("ExtraInstalled(bogus) = %v", err)
	}
}

func TestPrepareExtrasWithSavedDomains(t *testing.T) {
	saved := map[string]string{"wp": "blog.example.com", "pma": "db.example.com", "composer": "ignored.example.com"}
	// No input at all: the saved answers stand in for typing.
	got, err := PrepareExtrasWith([]string{"wp", "composer", "pma"}, saved, newPrompter("", nil))
	if err != nil {
		t.Fatal(err)
	}
	want := []PreparedExtra{{Name: "wp", Domain: "blog.example.com"}, {Name: "composer"}, {Name: "pma", Domain: "db.example.com"}}
	if !slices.Equal(got.Choices(), want) {
		t.Fatalf("choices = %+v, want %+v", got.Choices(), want)
	}
	// The operator's variable beats the saved answer.
	got, err = PrepareExtrasWith([]string{"wp"}, saved, newPrompter("", map[string]string{"MEOW_WP_DOMAIN": "new.example.com"}))
	if err != nil || got.Choices()[0].Domain != "new.example.com" {
		t.Fatalf("choices = %+v, %v; want the env domain", got.Choices(), err)
	}
	// A saved domain is checked like a typed one, including www aliases.
	_, err = PrepareExtrasWith([]string{"wp", "pma"}, map[string]string{"wp": "a.example.com", "pma": "www.a.example.com"}, newPrompter("", nil))
	if err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("err = %v, want a server name conflict", err)
	}
}
