package stack

import (
	"slices"
	"strings"
	"testing"
)

func TestExtraSpecsDescribeEveryApp(t *testing.T) {
	for _, name := range AllExtras {
		spec, ok := extraSpecOf(name)
		if !ok || spec.label == "" || spec.installed == nil {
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
	if got := ExtraServerNames("wp", "Blog.Example.com"); !slices.Equal(got, []string{"blog.example.com", "www.blog.example.com"}) {
		t.Errorf("ExtraServerNames(wp) = %v", got)
	}
	if got := ExtraServerNames("panel", "panel.example.com"); !slices.Equal(got, []string{"panel.example.com"}) {
		t.Errorf("ExtraServerNames(panel) = %v", got)
	}
	if _, err := (&Stack{}).ExtraInstalled("bogus", ""); err == nil || !strings.Contains(err.Error(), "Unknown extra 'bogus'") {
		t.Errorf("ExtraInstalled(bogus) = %v", err)
	}
}
