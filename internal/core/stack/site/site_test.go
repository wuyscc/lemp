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
