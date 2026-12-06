package db

import (
	"regexp"
	"strings"
	"testing"
)

func TestClassifyLive(t *testing.T) {
	rw := strings.Split(Presets["read_write"], ", ")
	ro := strings.Split(Presets["read_only"], ", ")
	cases := []struct {
		name  string
		names []string
		want  string
		ok    bool
	}{
		{"all privileges", []string{"ALL PRIVILEGES"}, "all", true},
		{"all lowercase", []string{"all privileges"}, "all", true},
		{"every allowlisted privilege", PrivilegeList, "all", true},
		{"all plus extras", append([]string{"GRANT OPTION"}, PrivilegeList...), "all", true},
		{"read_write exact", rw, "read_write", true},
		{"read_write unordered lowercase", []string{"execute", "show view", "select", "insert", "update", "delete", "lock tables", "create temporary tables"}, "read_write", true},
		{"read_only exact", ro, "read_only", true},
		{"read_only reversed", []string{"SHOW VIEW", "SELECT"}, "read_only", true},
		{"custom list canonical order", []string{"insert", "select", "drop"}, "SELECT, INSERT, DROP", true},
		{"custom single", []string{"SELECT"}, "SELECT", true},
		{"outside the allowlist", []string{"SELECT", "FILE"}, "", false},
		{"usage only", []string{"USAGE"}, "", false},
		{"empty", nil, "", false},
	}
	for _, c := range cases {
		got, ok := ClassifyLive(c.names)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: ClassifyLive(%v) = %q, %v; want %q, %v", c.name, c.names, got, ok, c.want, c.ok)
		}
	}
}

func TestRulesPayload(t *testing.T) {
	r := GetRules()
	if !reflectEq(r.Presets, PresetNames) || !reflectEq(r.Hosts, Hosts) || r.PrivilegeList == nil || r.NamePattern == "" || r.PasswordPattern == "" {
		t.Fatalf("%+v", r)
	}
	// the shipped sources are the validators' own regexes
	if !identRe.MatchString("shop_1") || regexp.MustCompile(r.NamePattern).String() != identRe.String() ||
		regexp.MustCompile(r.PasswordPattern).String() != passRe.String() {
		t.Fatalf("patterns drifted: %q %q", r.NamePattern, r.PasswordPattern)
	}
	for _, p := range PresetNames {
		if _, ok := Presets[p]; !ok {
			t.Errorf("unknown preset %q", p)
		}
	}
	if len(PresetNames) != len(Presets) {
		t.Errorf("PresetNames %v vs Presets %v", PresetNames, Presets)
	}
}

func reflectEq(a, b []string) bool { return strings.Join(a, "\x00") == strings.Join(b, "\x00") }
