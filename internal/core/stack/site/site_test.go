package site

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"meow/internal/core/stack/nginx"
)

func TestHeaderParseRoundTrip(t *testing.T) {
	conf := Header("wordpress", "8.3", "/var/www/a.com") + "server {\n    server_name a.com www.a.com;\n    root /var/www/a.com/public;\n    listen 443 ssl;\n}\n"
	v := Parse(conf)
	want := Vhost{Meow: true, Managed: true, Type: "wordpress", PHP: "8.3", Base: "/var/www/a.com",
		Names: []string{"a.com", "www.a.com"}, DocRoot: "/var/www/a.com/public", SSL: true}
	if !reflect.DeepEqual(v, want) {
		t.Fatalf("%+v", v)
	}
	if !v.HasName("www.a.com") || v.HasName("b.com") {
		t.Fatal("HasName")
	}
	if h := Header("static", "", "/b"); !strings.HasPrefix(h, "# meow-lemp: type=static php=-\n# root: /b\n"+ManagedMark) {
		t.Fatal(h)
	}
	if v := Parse("server { }\n"); v.Meow {
		t.Fatal("foreign vhost is not meow's")
	}
}

func TestTypeFor(t *testing.T) {
	for _, c := range []struct {
		php, prev, want string
	}{{"", "", "static"}, {"8.3", "", "php"}, {"8.3", "wordpress", "wordpress"}, {"", "wordpress", "static"}, {"8.3", "static", "php"}, {"", "static", "static"}} {
		if got := TypeFor(c.php, Vhost{Type: c.prev}); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
}

func TestValidSetting(t *testing.T) {
	for _, kv := range [][2]string{{"error_reporting", "E_ALL & ~E_NOTICE"}, {"error_reporting", "32767"}, {"date.timezone", "UTC"}, {"post_max_size", "1G"}, {"opcache.enable", "On"}} {
		if !ValidSetting(kv[0], kv[1]) {
			t.Errorf("%v rejected", kv)
		}
	}
	for _, kv := range [][2]string{{"nope", "1"}, {"post_max_size", "12345678901M"}, {"error_reporting", "1234567"},
		{"error_reporting", "E_ALL\n& E_X"}, {"error_reporting", "E_ALL  & E_X"}, {"max_input_vars", "-1"}, {"date.timezone", "Europe/../x y"}} {
		if ValidSetting(kv[0], kv[1]) {
			t.Errorf("%v accepted", kv)
		}
	}
}

func TestVhosts(t *testing.T) {
	l := nginx.At(t.TempDir())
	d := In(l)
	if err := os.MkdirAll(filepath.Dir(l.PHPSnippet()), 0o755); err != nil {
		t.Fatal(err)
	}
	w := func(name, body string) { os.WriteFile(filepath.Join(d.Dir, name), []byte(body), 0o644) }
	if d.Snippet() != "" {
		t.Fatal("snippet before it exists")
	}
	os.WriteFile(l.PHPSnippet(), []byte("x"), 0o644)
	if d.Snippet() != l.PHPSnippet() {
		t.Fatal(d.Snippet())
	}
	w("b.com.conf", "# meow-lemp: type=php php=8.3\nserver {}\n")
	w("a.com.conf", "# meow-lemp: type=static php=-\nserver {}\n")
	w("m.com.conf", Header("php", "8.3", "/x")+"server {}\n")
	w("f.com.conf", "server {}\n")
	w("x.com.conf", "# meow-lemp: type=weird php=-\n")
	w("bad_name.conf", "# meow-lemp: type=php php=-\n")
	got, err := d.Scan(func(s string) bool { return !strings.Contains(s, "_") })
	if err != nil || len(got) != 2 || got[0].Domain != "a.com" || got[1].Domain != "b.com" {
		t.Fatalf("%+v %v", got, err)
	}
	if s, err := d.Read("nope.com"); s != "" || err != nil {
		t.Fatal(s, err)
	}
	if s, _ := d.Read("f.com"); s != "server {}\n" {
		t.Fatal(s)
	}
	os.Symlink("f.com.conf", filepath.Join(d.Dir, "l.com.conf"))
	if _, err := d.Read("l.com"); err != ErrNotRegular {
		t.Fatal(err)
	}
}

func TestMayReplaceAndMayDelete(t *testing.T) {
	foreign := Vhost{}
	installer := Vhost{Meow: true, Type: "php", PHP: "8.3"}
	managed := Vhost{Meow: true, Managed: true, Type: "php", PHP: "8.3"}
	userEdited := Vhost{Meow: true, Managed: true, UserEdited: true, Type: "php", PHP: "8.3"}

	for _, tc := range []struct {
		name   string
		v      Vhost
		exists bool
		adopt  bool
		reset  bool
		want   error
	}{
		{"absent", foreign, false, false, false, nil},
		{"foreign", foreign, true, false, false, ErrConflict},
		{"foreign+adopt", foreign, true, true, false, ErrConflict},
		{"installer", installer, true, false, false, ErrConflict},
		{"installer+adopt", installer, true, true, false, nil},
		{"managed", managed, true, false, false, nil},
		{"userEdited", userEdited, true, false, false, ErrUserEdited},
		{"userEdited+adopt", userEdited, true, true, false, ErrUserEdited},
		{"userEdited+reset", userEdited, true, false, true, nil},
	} {
		if got := MayReplace(tc.v, tc.exists, tc.adopt, tc.reset); got != tc.want {
			t.Errorf("MayReplace(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	for _, tc := range []struct {
		name   string
		v      Vhost
		exists bool
		adopt  bool
		want   error
	}{
		{"absent", foreign, false, false, nil},
		{"foreign", foreign, true, false, ErrConflict},
		{"foreign+adopt", foreign, true, true, ErrConflict},
		{"installer", installer, true, false, ErrConflict},
		{"installer+adopt", installer, true, true, nil},
		{"managed", managed, true, false, nil},
		{"userEdited", userEdited, true, false, nil},
	} {
		if got := MayDelete(tc.v, tc.exists, tc.adopt); got != tc.want {
			t.Errorf("MayDelete(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestScanImportable(t *testing.T) {
	const sitesRoot = "/var/www"
	hasPHP := func(v string) bool { return v == "8.3" }

	cases := []struct {
		name   string
		domain string
		v      Vhost
		want   ImportCandidate
	}{
		{
			name:   "static default base",
			domain: "old.example.com",
			v:      Vhost{Meow: true, Type: "static", DocRoot: "/var/www/old.example.com/public"},
			want:   ImportCandidate{Domain: "old.example.com", Type: "static", Root: "public", Importable: true},
		},
		{
			name:   "wordpress with ssl and explicit base",
			domain: "wp.example.com",
			v:      Vhost{Meow: true, Type: "wordpress", PHP: "8.3", Base: "/var/www/wp.example.com", DocRoot: "/var/www/wp.example.com/public", SSL: true},
			want:   ImportCandidate{Domain: "wp.example.com", Type: "wordpress", PHP: "8.3", Root: "public", SSL: true, Importable: true},
		},
		{
			name:   "docroot equals base",
			domain: "root.example.com",
			v:      Vhost{Meow: true, Type: "static", DocRoot: "/var/www/root.example.com"},
			want:   ImportCandidate{Domain: "root.example.com", Type: "static", Root: "", Importable: true},
		},
		{
			name:   "base outside sitesRoot",
			domain: "custom.example.com",
			v:      Vhost{Meow: true, Type: "php", PHP: "8.3", Base: "/srv/custom", DocRoot: "/srv/custom/public"},
			want:   ImportCandidate{Domain: "custom.example.com", Type: "php", PHP: "8.3", Reason: "site directory is outside the site folder"},
		},
		{
			name:   "docroot outside site dir",
			domain: "odd.example.com",
			v:      Vhost{Meow: true, Type: "php", PHP: "8.3", DocRoot: "/var/elsewhere"},
			want:   ImportCandidate{Domain: "odd.example.com", Type: "php", PHP: "8.3", Reason: "document root is outside the site directory"},
		},
		{
			name:   "unsupported relative docroot",
			domain: "dot.example.com",
			v:      Vhost{Meow: true, Type: "static", DocRoot: "/var/www/dot.example.com/.hidden"},
			want:   ImportCandidate{Domain: "dot.example.com", Type: "static", Reason: "unsupported document root"},
		},
		{
			name:   "php not installed",
			domain: "oldphp.example.com",
			v:      Vhost{Meow: true, Type: "php", PHP: "7.4", DocRoot: "/var/www/oldphp.example.com/public"},
			want:   ImportCandidate{Domain: "oldphp.example.com", Type: "php", PHP: "7.4", Reason: "PHP 7.4 is not installed"},
		},
		{
			name:   "php site missing php version",
			domain: "nophp.example.com",
			v:      Vhost{Meow: true, Type: "wordpress", DocRoot: "/var/www/nophp.example.com/public"},
			want:   ImportCandidate{Domain: "nophp.example.com", Type: "wordpress", Reason: "PHP site without a PHP version"},
		},
	}

	for _, tc := range cases {
		if got := ScanImportable(tc.domain, tc.v, sitesRoot, hasPHP); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestValidRelDocRootAndAbsBaseDir(t *testing.T) {
	for _, good := range []string{"", "public", "web/public", "a_b/c-1.0"} {
		if !ValidRelDocRoot(good) {
			t.Errorf("ValidRelDocRoot(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"/public", ".hidden", "../up", "a/./b", "a/b/c/d/e/f/g/h/i"} {
		if ValidRelDocRoot(bad) {
			t.Errorf("ValidRelDocRoot(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{"/var/www", "/srv/sites/a.com"} {
		if !ValidAbsBaseDir(good) {
			t.Errorf("ValidAbsBaseDir(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"", "/", "/etc/nginx", "/var/../etc", "var/www"} {
		if ValidAbsBaseDir(bad) {
			t.Errorf("ValidAbsBaseDir(%q) = true, want false", bad)
		}
	}
}
