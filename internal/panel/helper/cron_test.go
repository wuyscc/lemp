package helper

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidCronSchedule(t *testing.T) {
	ok := []string{"* * * * *", "*/5 * * * *", "0 3 * * 1-5", "0,30 8-18 * * *", "15 2 1 */2 0", "0 0 * * 7", "1-10/2 * * * *", "@daily", "@hourly", "@weekly", "@monthly", "@yearly"}
	bad := []string{"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * 32 * *", "* * * 13 *", "* * * * 8",
		"@reboot", "@annually", "@daily ", "*/0 * * * *", "5/10 * * * *", "5-1 * * * *", "* * * jan *", "* * * * mon", "; rm -rf /",
		"*  * * * *", " * * * * *", "$(x) * * * *", "1,,2 * * * *", "-1 * * * *", "100 * * * *", "*/100 * * * *", "* * * * *\n* * * * *"}
	for _, s := range ok {
		if !ValidCronSchedule(s) {
			t.Errorf("%q rejected", s)
		}
	}
	for _, s := range bad {
		if ValidCronSchedule(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestValidCronScript(t *testing.T) {
	ok := []string{"cron.php", "scripts/run.php", "a/b/c/d.php", "My-Script_1.v2.php"}
	bad := []string{"", "cron", "cron.txt", "/abs/cron.php", "../cron.php", "a/../b.php", ".hidden.php", "a b.php", "a;b.php", "a$b.php",
		"a`b`.php", "a\nb.php", "a//b.php", "a/b/c/d/e/f/g/h/i.php", ".php"}
	for _, s := range ok {
		if !ValidCronScript(s) {
			t.Errorf("%q rejected", s)
		}
	}
	for _, s := range bad {
		if ValidCronScript(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestCronGolden(t *testing.T) {
	s := layoutServer(t, "env.json")
	out, err := s.renderCron(CronWriteArgs{Domain: "example.com", Entries: []CronEntry{
		{Schedule: "*/5 * * * *", Kind: CronPHP, Script: "scripts/queue.php", Enabled: true},
		{Schedule: "0 3 * * 1-5", Kind: CronPHP, Script: "cron.php", Enabled: false},
		{Schedule: "* * * * *", Kind: CronArtisan, Enabled: true},
		{Schedule: "@daily", Kind: CronPHP, Script: "daily.php", Enabled: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "cron.d/lemp-example_com", out)
}

func TestCronWrite(t *testing.T) {
	f := newFileFix(t)
	file := filepath.Join(f.s.cfg.CronDir, "lemp-example_com")
	entries := []CronEntry{{Schedule: "*/5 * * * *", Kind: CronPHP, Script: "cron.php", Enabled: true}}
	wantCode(t, do(f.s, ActionCronWrite, CronWriteArgs{Domain: "example.com", Entries: entries}), "")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "*/5 * * * * nginx php "+f.site+"/cron.php >/dev/null 2>&1\n") {
		t.Fatalf("file:\n%s", b)
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v", fi.Mode())
	}
	// No entries removes the file; again is a no-op.
	wantCode(t, do(f.s, ActionCronWrite, CronWriteArgs{Domain: "example.com"}), "")
	if _, err := os.Stat(file); err == nil {
		t.Fatal("file not removed")
	}
	wantCode(t, do(f.s, ActionCronWrite, CronWriteArgs{Domain: "example.com"}), "")
}

func TestCronWriteValidates(t *testing.T) {
	f := newFileFix(t)
	good := CronEntry{Schedule: "* * * * *", Kind: CronPHP, Script: "a.php", Enabled: true}
	cases := map[string]CronWriteArgs{
		"domain":   {Domain: "../x", Entries: []CronEntry{good}},
		"schedule": {Domain: "example.com", Entries: []CronEntry{{Schedule: "* * * * * x", Kind: CronPHP, Script: "a.php"}}},
		"script":   {Domain: "example.com", Entries: []CronEntry{{Schedule: "* * * * *", Kind: CronPHP, Script: "a.php; reboot"}}},
		"kind":     {Domain: "example.com", Entries: []CronEntry{{Schedule: "* * * * *", Kind: "sh", Script: "a.php"}}},
		"artisan":  {Domain: "example.com", Entries: []CronEntry{{Schedule: "* * * * *", Kind: CronArtisan, Script: "x.php"}}},
		"too many": {Domain: "example.com", Entries: make([]CronEntry, MaxCronEntries+1)},
	}
	for name, a := range cases {
		wantCode(t, do(f.s, ActionCronWrite, a), CodeInvalidArgs)
		if ents, _ := os.ReadDir(f.s.cfg.CronDir); len(ents) != 0 {
			t.Fatalf("%s: wrote %v", name, ents)
		}
	}
	// A failed validation leaves the existing file alone.
	wantCode(t, do(f.s, ActionCronWrite, CronWriteArgs{Domain: "example.com", Entries: []CronEntry{good}}), "")
	wantCode(t, do(f.s, ActionCronWrite, cases["script"]), CodeInvalidArgs)
	if ents, _ := os.ReadDir(f.s.cfg.CronDir); len(ents) != 1 {
		t.Fatal(ents)
	}
}

func TestCronCommandDomainsDistinct(t *testing.T) {
	if cronFile("a.b-c.com") == cronFile("a-b.c.com") || strings.Contains(cronFile("a.b.com"), ".") {
		t.Fatal("cron file names collide or contain dots")
	}
}
