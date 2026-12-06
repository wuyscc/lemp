package site

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestVhostHeaderWriteReadAndList(t *testing.T) {
	tmp := t.TempDir()
	confDir := filepath.Join(tmp, "nginx", "conf.d")
	sitesRoot := filepath.Join(tmp, "www")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	v := Vhosts{Dir: confDir, SitesRoot: sitesRoot}

	bodyA := "server {\n    server_name a.example.com www.a.example.com;\n    error_log /x;\n}\n"
	if err := v.Write("a.example.com", "php", "8.3", "/srv/a", bodyA); err != nil {
		t.Fatal(err)
	}
	rawA, err := os.ReadFile(v.Path("a.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	linesA := strings.Split(string(rawA), "\n")
	if linesA[0] != "# meow-lemp: type=php php=8.3" || linesA[1] != "# root: /srv/a" {
		t.Fatalf("header = %q / %q", linesA[0], linesA[1])
	}
	if linesA[2] != "server {" {
		t.Fatalf("body line 3 = %q", linesA[2])
	}
	if st, err := os.Stat(v.Path("a.example.com")); err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("mode = %v, err = %v", st.Mode().Perm(), err)
	}

	if got, err := v.Get("a.example.com", "type"); err != nil || got != "php" {
		t.Fatalf("type = %q, %v", got, err)
	}
	if got, err := v.Get("a.example.com", "php"); err != nil || got != "8.3" {
		t.Fatalf("php = %q, %v", got, err)
	}
	if got, err := v.Get("a.example.com", "root"); err != nil || got != "/srv/a" {
		t.Fatalf("root = %q, %v", got, err)
	}
	if _, err := v.Get("a.example.com", "bogus"); err == nil {
		t.Fatal("expected error for unknown key")
	}

	// php=- and omitted root
	if err := v.Write("panel.example.com", "panel", "", "", "server {}\n"); err != nil {
		t.Fatal(err)
	}
	rawPanel, err := os.ReadFile(v.Path("panel.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(rawPanel), "# meow-lemp: type=panel php=-\n") {
		t.Fatalf("panel header = %q", string(rawPanel))
	}
	if strings.Contains(string(rawPanel), "# root:") {
		t.Fatalf("unexpected # root: in %q", string(rawPanel))
	}
	if got, err := v.Get("panel.example.com", "php"); err != nil || got != "" {
		t.Fatalf("panel php = %q, %v", got, err)
	}

	// keys in any order + root fallback
	if err := os.WriteFile(v.Path("old.example.com"), []byte("# meow-lemp: php=8.2 type=static\nserver {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	typ, err := v.Get("old.example.com", "type")
	if err != nil || typ != "static" {
		t.Fatalf("old type = %q, %v", typ, err)
	}
	phpVer, err := v.Get("old.example.com", "php")
	if err != nil || phpVer != "8.2" {
		t.Fatalf("old php = %q, %v", phpVer, err)
	}
	root, err := v.Get("old.example.com", "root")
	if err != nil || root != filepath.Join(sitesRoot, "old.example.com") {
		t.Fatalf("old root = %q, %v", root, err)
	}

	// foreign and missing refusal
	if err := os.WriteFile(v.Path("foreign.example.com"), []byte("server { server_name f.example.com; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if v.IsOurs("foreign.example.com") {
		t.Fatal("foreign should not be ours")
	}
	if v.IsOurs("none.example.com") {
		t.Fatal("missing should not be ours")
	}
	if _, err := v.Get("foreign.example.com", "type"); err == nil {
		t.Fatal("Get should refuse foreign")
	}
	if _, err := v.Get("none.example.com", "type"); err == nil {
		t.Fatal("Get should refuse missing")
	}

	gotList, err := v.List()
	if err != nil {
		t.Fatal(err)
	}
	wantList := []string{"a.example.com", "old.example.com", "panel.example.com"}
	if !reflect.DeepEqual(gotList, wantList) {
		t.Fatalf("List = %v, want %v", gotList, wantList)
	}
}

func TestVhostIncludes(t *testing.T) {
	confDir := filepath.Join(t.TempDir(), "conf.d")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	v := Vhosts{Dir: confDir}

	bodyB := "server {\n    server_name b.example.com;\n    client_max_body_size 64m;\n    location / {\n        fastcgi_read_timeout 60s;\n    }\n}\n"
	if err := v.Write("b.example.com", "php", "8.3", "", bodyB); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v.Path("foreign.example.com"), []byte("server { server_name f.example.com; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := v.IncludeAdd("b.example.com", "/s/one.conf"); err != nil {
		t.Fatal(err)
	}
	rawB, _ := os.ReadFile(v.Path("b.example.com"))
	linesB := strings.Split(string(rawB), "\n")
	if linesB[3] != "    include /s/one.conf;" {
		t.Fatalf("line 4 = %q", linesB[3])
	}
	if !v.IncludeHas("b.example.com", "/s/one.conf") {
		t.Fatal("expected IncludeHas true")
	}
	if v.IncludeHas("b.example.com", "/s/one") {
		t.Fatal("expected IncludeHas false for prefix")
	}

	// idempotent
	if err := v.IncludeAdd("b.example.com", "/s/one.conf"); err != nil {
		t.Fatal(err)
	}
	rawB, _ = os.ReadFile(v.Path("b.example.com"))
	if strings.Count(string(rawB), "include /s/one.conf;") != 1 {
		t.Fatalf("expected exactly 1 include /s/one.conf;, got:\n%s", string(rawB))
	}

	// dropDirectives
	if err := v.IncludeAdd("b.example.com", "/s/two.conf", "client_max_body_size", "fastcgi_read_timeout"); err != nil {
		t.Fatal(err)
	}
	rawB, _ = os.ReadFile(v.Path("b.example.com"))
	if strings.Contains(string(rawB), "client_max_body_size") || strings.Contains(string(rawB), "fastcgi_read_timeout") {
		t.Fatalf("replaced directives were not dropped:\n%s", string(rawB))
	}
	if strings.Count(string(rawB), "include /s/") != 2 {
		t.Fatalf("expected 2 includes, got:\n%s", string(rawB))
	}

	// remove
	if err := v.IncludeRemove("b.example.com", "/s/one.conf", "/s/nope.conf"); err != nil {
		t.Fatal(err)
	}
	rawB, _ = os.ReadFile(v.Path("b.example.com"))
	if strings.Contains(string(rawB), "/s/one.conf") || !strings.Contains(string(rawB), "include /s/two.conf;") {
		t.Fatalf("unexpected result after IncludeRemove:\n%s", string(rawB))
	}

	// foreign refusal on edits
	if err := v.IncludeAdd("foreign.example.com", "/s/one.conf"); err == nil {
		t.Fatal("IncludeAdd should refuse foreign")
	}
	rawF, _ := os.ReadFile(v.Path("foreign.example.com"))
	if strings.Contains(string(rawF), "include") {
		t.Fatalf("foreign file was modified:\n%s", string(rawF))
	}
	if err := v.IncludeRemove("foreign.example.com", "/s/one.conf"); err == nil {
		t.Fatal("IncludeRemove should refuse foreign")
	}
	if v.IncludeHas("foreign.example.com", "/s/one.conf") {
		t.Fatal("IncludeHas should be false for foreign")
	}
}
