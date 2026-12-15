package rpc

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/stack/site"
)

func TestGetRulesContract(t *testing.T) {
	r := GetRules()

	// All exported patterns must compile.
	patterns := map[string]string{
		"site.domain_pattern":    `^` + r.Site.DomainPattern + `$`,
		"site.root_pattern":      r.Site.RootPattern,
		"site.url_path_pattern":  r.Site.URLPathPattern,
		"site.url_pattern":       r.Site.URLPattern,
		"site.auth_user_pattern": r.Site.AuthUserPattern,
		"backup.target.endpoint": r.Backup.Target.Endpoint,
		"backup.target.host":     r.Backup.Target.Host,
		"backup.target.bucket":   r.Backup.Target.Bucket,
		"backup.target.region":   r.Backup.Target.Region,
		"backup.target.prefix":   r.Backup.Target.Prefix,
		"backup.target.user":     r.Backup.Target.User,
		"backup.target.finger":   r.Backup.Target.Finger,
		"backup.target.dir_seg":  r.Backup.Target.DirSeg,
		"cron.field_pattern":     r.Cron.FieldPattern,
		"cron.script_pattern":    r.Cron.ScriptPattern,
	}
	compiled := make(map[string]*regexp.Regexp, len(patterns))
	for name, pat := range patterns {
		if pat == "" {
			t.Fatalf("%s is empty", name)
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			t.Fatalf("%s failed to compile (%q): %v", name, pat, err)
		}
		compiled[name] = re
	}

	// Site rules match helper constants & validators.
	if r.Site.MaxDomainLen != MaxDomainLen {
		t.Errorf("MaxDomainLen = %d, want %d", r.Site.MaxDomainLen, MaxDomainLen)
	}
	if r.Site.DomainPattern != site.DomainPattern {
		t.Errorf("DomainPattern = %q, want %q", r.Site.DomainPattern, site.DomainPattern)
	}
	if r.Site.MaxRedirects != MaxRedirects {
		t.Errorf("MaxRedirects = %d, want %d", r.Site.MaxRedirects, MaxRedirects)
	}
	for _, d := range []string{"example.com", "sub.example.co.uk", "BAD.COM", "localhost"} {
		want := site.ValidDomain(d)
		got := compiled["site.domain_pattern"].MatchString(d)
		if got != want {
			t.Errorf("domain %q: pattern match=%v, site.ValidDomain=%v", d, got, want)
		}
	}
	for _, p := range []string{"public", "a/b", ".hidden", "../up"} {
		want := ValidRoot(p)
		got := compiled["site.root_pattern"].MatchString(p)
		if got != want {
			t.Errorf("root %q: pattern match=%v, ValidRoot=%v", p, got, want)
		}
	}
	for _, u := range []string{"admin", "user.1-a", "bad user", ""} {
		want := ValidAuthUser(u)
		got := compiled["site.auth_user_pattern"].MatchString(u)
		if got != want {
			t.Errorf("auth_user %q: pattern match=%v, ValidAuthUser=%v", u, got, want)
		}
	}

	// PHP rules match helper constants.
	if !slices.Equal(r.PHP.PMs, PMs) {
		t.Errorf("PHP.PMs = %v, want %v", r.PHP.PMs, PMs)
	}
	if r.PHP.Children.Min != MinChildren || r.PHP.Children.Max != MaxChildren {
		t.Errorf("PHP.Children = %+v, want %d..%d", r.PHP.Children, MinChildren, MaxChildren)
	}
	if len(r.PHP.IniLimits) != len(IniLimits) {
		t.Errorf("PHP.IniLimits len = %d, want %d", len(r.PHP.IniLimits), len(IniLimits))
	}
	for k, v := range IniLimits {
		if r.PHP.IniLimits[k] != v {
			t.Errorf("PHP.IniLimits[%q] = %+v, want %+v", k, r.PHP.IniLimits[k], v)
		}
	}

	// Backup & Target rules match helper constants & validators.
	if r.Backup.Passphrase.Min != MinPassphrase || r.Backup.Passphrase.Max != MaxPassphrase {
		t.Errorf("Backup.Passphrase = %+v, want %d..%d", r.Backup.Passphrase, MinPassphrase, MaxPassphrase)
	}
	if r.Backup.MaxCredLen != maxCredLen || r.Backup.MaxPrivateKey != maxPrivateKey || r.Backup.PEMKeyStart != pemKeyStart {
		t.Errorf("Backup target limits mismatch: %+v", r.Backup)
	}
	for _, ep := range []string{"s3.example.com", "127.0.0.1:9000", "https://bad", "bad/path"} {
		want := validEndpoint(ep)
		got := compiled["backup.target.endpoint"].MatchString(ep)
		if got != want {
			t.Errorf("endpoint %q: pattern match=%v, validEndpoint=%v", ep, got, want)
		}
	}
	wantCodes := []string{
		CodeNoSpace, CodeDBFailed, CodeBusy, CodeTimeout, CodeIO, CodeNotFound,
		CodeBadPassphrase, CodeBadArchive, CodeInvalidArgs, CodeAuthFailed,
		CodeUnreachable, CodeHostKeyBad, CodeHostKeyMissing, CodeNoPermission,
		CodeTLS, CodeNoBucket, CodeRemoteFailed, CodeChecksum, CodeUploadUnverified,
	}
	for _, code := range wantCodes {
		if strings.TrimSpace(r.Backup.ErrorLabels[code]) == "" {
			t.Errorf("Backup.ErrorLabels missing or empty for %q", code)
		}
	}

	// Cron rules match helper constants & validators.
	if r.Cron.MaxEntries != MaxCronEntries {
		t.Errorf("Cron.MaxEntries = %d, want %d", r.Cron.MaxEntries, MaxCronEntries)
	}
	if !slices.Equal(r.Cron.Specials, CronSpecials) {
		t.Errorf("Cron.Specials = %v, want %v", r.Cron.Specials, CronSpecials)
	}
	if r.Cron.Ranges != cronRanges {
		t.Errorf("Cron.Ranges = %v, want %v", r.Cron.Ranges, cronRanges)
	}
	for _, s := range []string{"scripts/job.php", "job.php", "job.sh", "../bad.php"} {
		want := ValidCronScript(s)
		got := compiled["cron.script_pattern"].MatchString(s)
		if got != want {
			t.Errorf("cron script %q: pattern match=%v, ValidCronScript=%v", s, got, want)
		}
	}
}

func TestBoundsContains(t *testing.T) {
	b := Bounds{Min: 1, Max: 10}
	for _, tc := range []struct {
		n    int
		want bool
	}{
		{0, false},
		{1, true},
		{5, true},
		{10, true},
		{11, false},
	} {
		if got := b.Contains(tc.n); got != tc.want {
			t.Errorf("Bounds%v.Contains(%d) = %v, want %v", b, tc.n, got, tc.want)
		}
	}
}
