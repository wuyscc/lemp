package helper

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/siteschedule"
	"meow/internal/panel/helper/rpc"
)

func TestValidCronSchedule(t *testing.T) {
	ok := []string{"* * * * *", "*/5 * * * *", "0 3 * * 1-5", "0,30 8-18 * * *", "15 2 1 */2 0", "0 0 * * 7", "1-10/2 * * * *", "@daily", "@hourly", "@weekly", "@monthly", "@yearly"}
	bad := []string{"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * 32 * *", "* * * 13 *", "* * * * 8",
		"@reboot", "@annually", "@daily ", "*/0 * * * *", "5/10 * * * *", "5-1 * * * *", "* * * jan *", "* * * * mon", "; rm -rf /",
		"*  * * * *", " * * * * *", "$(x) * * * *", "1,,2 * * * *", "-1 * * * *", "100 * * * *", "*/100 * * * *", "* * * * *\n* * * * *"}
	for _, s := range ok {
		if !rpc.ValidCronSchedule(s) {
			t.Errorf("%q rejected", s)
		}
	}
	for _, s := range bad {
		if rpc.ValidCronSchedule(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestValidCronScript(t *testing.T) {
	ok := []string{"cron.php", "scripts/run.php", "a/b/c/d.php", "My-Script_1.v2.php"}
	bad := []string{"", "cron", "cron.txt", "/abs/cron.php", "../cron.php", "a/../b.php", ".hidden.php", "a b.php", "a;b.php", "a$b.php",
		"a`b`.php", "a\nb.php", "a//b.php", "a/b/c/d/e/f/g/h/i.php", ".php"}
	for _, s := range ok {
		if !rpc.ValidCronScript(s) {
			t.Errorf("%q rejected", s)
		}
	}
	for _, s := range bad {
		if rpc.ValidCronScript(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestCronGolden(t *testing.T) {
	dir := t.TempDir()
	schedules := siteschedule.Store{Dir: dir}
	change := schedules.PanelChange("example.com", "s_example_com", "/meow/example.com/public_html", "/usr/bin/php8.3", []siteschedule.Entry{
		{Schedule: "*/5 * * * *", Kind: rpc.CronPHP, Script: "scripts/queue.php", Enabled: true},
		{Schedule: "0 3 * * 1-5", Kind: rpc.CronPHP, Script: "cron.php", Enabled: false},
		{Schedule: "* * * * *", Kind: rpc.CronArtisan, Enabled: true},
		{Schedule: "@daily", Kind: rpc.CronPHP, Script: "daily.php", Enabled: true},
	})
	if _, _, err := change(); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(filepath.Join(dir, "lemp-example_com"))
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "cron.d/lemp-example_com", string(out))
}

func TestCronWrite(t *testing.T) {
	f := newFileFix(t)
	file := filepath.Join(f.s.cfg.CronDir, "lemp-example_com")
	entries := []rpc.CronEntry{{Schedule: "*/5 * * * *", Kind: rpc.CronPHP, Script: "cron.php", Enabled: true}}
	wantCode(t, do(f.s, rpc.ActionCronWrite, rpc.CronWriteArgs{Domain: "example.com", Entries: entries}), "")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "*/5 * * * * s_example_com php "+f.site+"/cron.php >/dev/null 2>&1\n") {
		t.Fatalf("file:\n%s", b)
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v", fi.Mode())
	}
	// No entries removes the file; again is a no-op.
	wantCode(t, do(f.s, rpc.ActionCronWrite, rpc.CronWriteArgs{Domain: "example.com"}), "")
	if _, err := os.Stat(file); err == nil {
		t.Fatal("file not removed")
	}
	wantCode(t, do(f.s, rpc.ActionCronWrite, rpc.CronWriteArgs{Domain: "example.com"}), "")
}

func TestCronWriteValidates(t *testing.T) {
	f := newFileFix(t)
	good := rpc.CronEntry{Schedule: "* * * * *", Kind: rpc.CronPHP, Script: "a.php", Enabled: true}
	cases := map[string]rpc.CronWriteArgs{
		"domain":   {Domain: "../x", Entries: []rpc.CronEntry{good}},
		"identity": {Domain: "example.com", HostID: "invalid", Entries: []rpc.CronEntry{good}},
		"schedule": {Domain: "example.com", Entries: []rpc.CronEntry{{Schedule: "* * * * * x", Kind: rpc.CronPHP, Script: "a.php"}}},
		"script":   {Domain: "example.com", Entries: []rpc.CronEntry{{Schedule: "* * * * *", Kind: rpc.CronPHP, Script: "a.php; reboot"}}},
		"kind":     {Domain: "example.com", Entries: []rpc.CronEntry{{Schedule: "* * * * *", Kind: "sh", Script: "a.php"}}},
		"artisan":  {Domain: "example.com", Entries: []rpc.CronEntry{{Schedule: "* * * * *", Kind: rpc.CronArtisan, Script: "x.php"}}},
		"too many": {Domain: "example.com", Entries: make([]rpc.CronEntry, rpc.MaxCronEntries+1)},
	}
	for name, a := range cases {
		wantCode(t, do(f.s, rpc.ActionCronWrite, a), rpc.CodeInvalidArgs)
		if ents, _ := os.ReadDir(f.s.cfg.CronDir); len(ents) != 0 {
			t.Fatalf("%s: wrote %v", name, ents)
		}
	}
	// A failed validation leaves the existing file alone.
	wantCode(t, do(f.s, rpc.ActionCronWrite, rpc.CronWriteArgs{Domain: "example.com", Entries: []rpc.CronEntry{good}}), "")
	wantCode(t, do(f.s, rpc.ActionCronWrite, cases["script"]), rpc.CodeInvalidArgs)
	if ents, _ := os.ReadDir(f.s.cfg.CronDir); len(ents) != 1 {
		t.Fatal(ents)
	}
}

func TestCronWriteRejectsReplacedSite(t *testing.T) {
	f := newFileFix(t)
	file := filepath.Join(f.s.cfg.CronDir, "lemp-example_com")
	args := rpc.CronWriteArgs{
		Domain: "example.com", HostID: "00112233",
		Entries: []rpc.CronEntry{{Schedule: "@daily", Kind: rpc.CronArtisan, Enabled: true}},
	}
	wantCode(t, do(f.s, rpc.ActionCronWrite, args), "")
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	args.HostID = "abcd1234"
	args.Entries[0].Schedule = "@hourly"
	wantCode(t, do(f.s, rpc.ActionCronWrite, args), rpc.CodeSiteIdentityChanged)
	args.Entries = nil
	wantCode(t, do(f.s, rpc.ActionCronWrite, args), rpc.CodeSiteIdentityChanged)
	after, err := os.ReadFile(file)
	if err != nil || string(after) != string(before) {
		t.Fatalf("schedule changed for a stale identity: %v\n%s", err, after)
	}
}

func TestCronCommandDomainsDistinct(t *testing.T) {
	if siteschedule.PanelFile("a.b-c.com") == siteschedule.PanelFile("a-b.c.com") || strings.Contains(siteschedule.PanelFile("a.b.com"), ".") {
		t.Fatal("cron file names collide or contain dots")
	}
}

func TestCronWriteIsolatedAndPHPBin(t *testing.T) {
	f := newIsoFixture(t, true)
	wantCode(t, do(f.s, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: "a.example.com"}), "")

	// PHP 8.3 artisan cron uses site user and /usr/bin/php8.3.
	wantCode(t, do(f.s, rpc.ActionCronWrite, rpc.CronWriteArgs{
		Domain:  "a.example.com",
		PHP:     "8.3",
		Entries: []rpc.CronEntry{{Schedule: "* * * * *", Kind: rpc.CronArtisan, Enabled: true}},
	}), "")

	paths, _ := isolation.PathsFor(f.root, "a.example.com")
	got := readOr(filepath.Join(f.cronDir, "lemp-a_example_com"), "")
	wantLine := "* * * * * s_a_example_com_e6d88828f9 /usr/bin/php8.3 " + paths.Code + "/artisan schedule:run >/dev/null 2>&1"
	if !strings.Contains(got, wantLine) {
		t.Errorf("cron file missing %q:\n%s", wantLine, got)
	}

	// Static site (PHP == "") uses the default PHP.
	wantCode(t, do(f.s, rpc.ActionCronWrite, rpc.CronWriteArgs{
		Domain:  "a.example.com",
		Entries: []rpc.CronEntry{{Schedule: "0 * * * *", Kind: rpc.CronPHP, Script: "job.php", Enabled: true}},
	}), "")
	got = readOr(filepath.Join(f.cronDir, "lemp-a_example_com"), "")
	wantStatic := "0 * * * * s_a_example_com_e6d88828f9 /usr/bin/php8.3 " + paths.Code + "/job.php >/dev/null 2>&1"
	if !strings.Contains(got, wantStatic) {
		t.Errorf("static cron missing %q:\n%s", wantStatic, got)
	}

	// RHEL Remi PHP binary path.
	if gotBin := rpc.PHPBin("rhel", "8.3"); gotBin != "/opt/remi/php83/root/usr/bin/php" {
		t.Errorf("PHPBin(rhel, 8.3) = %q", gotBin)
	}
}
