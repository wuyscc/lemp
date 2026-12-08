package isolation

import (
	"path/filepath"
	"testing"
)

func TestHome(t *testing.T) {
	if got := Home(""); got != "/meow" {
		t.Errorf("Home(\"\") = %q, want /meow", got)
	}
	if got := Home("/tmp/r"); got != "/tmp/r/meow" {
		t.Errorf("Home = %q, want /tmp/r/meow", got)
	}
}

func TestPathsFor(t *testing.T) {
	root := t.TempDir()
	got, err := PathsFor(root, "a.example.com")
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "meow", "a.example.com")
	want := Paths{
		Base:      base,
		Code:      base + "/public_html",
		Conf:      base + "/conf.d",
		NginxConf: base + "/conf.d/nginx",
		PHPIni:    base + "/conf.d/php.ini",
		Logs:      base + "/logs",
		NginxLogs: base + "/logs/nginx",
		PHPLogs:   base + "/logs/php",
		Tmp:       base + "/tmp",
		Sessions:  base + "/sessions",
	}
	if got != want {
		t.Errorf("PathsFor = %+v\nwant %+v", got, want)
	}
}

func TestPathsForRejectsAnythingButAHostName(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "../x", "a/b", "/etc", "a..b", ".a.com", "a.com.", "A.com", "a b", "a.com\n", "a.com;"} {
		if p, err := PathsFor(t.TempDir(), bad); err == nil {
			t.Errorf("PathsFor(%q) = %q, want an error", bad, p.Base)
		}
	}
}
