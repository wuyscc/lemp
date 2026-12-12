package site

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/isolation"
)

func testServing(t *testing.T, typ string) Serving {
	t.Helper()
	paths, err := isolation.PathsFor("", "a.example.com")
	if err != nil {
		t.Fatal(err)
	}
	return Serving{
		Entry: isolation.Entry{Domain: "a.example.com", ID: "0123abcd", User: "s_a_example_com"},
		Paths: paths, Type: typ, PHP: "8.3", SockDir: "/run/php",
		Names: "a.example.com www.a.example.com", DocRoot: paths.Code, VhostDir: t.TempDir(),
	}
}

// The installer and panel vhosts are different templates (see the task 4
// report for every difference), but they serve the same site facts.
func TestVhostStylesServeTheSameSiteFacts(t *testing.T) {
	for _, typ := range []string{"php", "static", "wordpress", "laravel"} {
		t.Run(typ, func(t *testing.T) {
			sv := testServing(t, typ)
			panel, err := sv.Vhost()
			if err != nil {
				t.Fatal(err)
			}
			sv.Style = InstallerVhost
			installer, err := sv.Vhost()
			if err != nil {
				t.Fatal(err)
			}
			p, i := Parse(panel), Parse(installer)
			if !p.Managed || i.Managed {
				t.Errorf("managed: panel %t, installer %t", p.Managed, i.Managed)
			}
			if p.Type != typ || i.Type != typ || p.PHP != "8.3" || i.PHP != "8.3" ||
				p.Base != sv.Paths.Code || i.Base != sv.Paths.Code ||
				!slices.Equal(p.Names, i.Names) || p.DocRoot != sv.DocRoot || i.DocRoot != sv.DocRoot {
				t.Errorf("site facts differ:\npanel     %+v\ninstaller %+v", p, i)
			}
			shared := []string{
				filepath.Join(sv.Paths.NginxLogs, "access.log") + " meow_json buffer=32k flush=5s;",
				filepath.Join(sv.Paths.NginxLogs, "error.log") + ";",
				"include " + filepath.Join(sv.Paths.NginxConf, "*.conf") + ";",
			}
			if typ != "static" {
				shared = append(shared, "fastcgi_pass unix:/run/php/meow-0123abcd-83.sock;")
			}
			for _, want := range shared {
				if !strings.Contains(panel, want) || !strings.Contains(installer, want) {
					t.Errorf("%q missing:\n--- panel\n%s\n--- installer\n%s", want, panel, installer)
				}
			}
			if typ == "static" && (strings.Contains(panel, "fastcgi_pass") || strings.Contains(installer, "fastcgi_pass")) {
				t.Error("a static site passes requests to PHP")
			}
		})
	}
}

func TestInstallerVhostRefusesPanelOnlySettings(t *testing.T) {
	for name, set := range map[string]func(*Serving){
		"port":     func(s *Serving) { s.HTTPPort = 8080 },
		"https":    func(s *Serving) { s.CertDir = "/etc/nginx/lemp-certs/a.example.com" },
		"auth":     func(s *Serving) { s.Htpasswd = "/etc/nginx/lemp-htpasswd/a.example.com" },
		"redirect": func(s *Serving) { s.Redirects = []VhostRedirect{{From: "/a", To: "/b", Code: 301}} },
		"snippet":  func(s *Serving) { s.Snippets = []string{"/etc/nginx/conf.d/snippets/x.conf"} },
	} {
		sv := testServing(t, "php")
		sv.Style = InstallerVhost
		set(&sv)
		if _, err := sv.Vhost(); err == nil {
			t.Errorf("%s: an installer vhost accepted it", name)
		}
	}
}

func TestStaticSiteHasNoSocketOrPool(t *testing.T) {
	sv := testServing(t, "static")
	if sv.Sock() != "" {
		t.Errorf("Sock = %q", sv.Sock())
	}
	if _, _, err := sv.Pool(nil); err == nil {
		t.Error("rendered a pool for a static site")
	}
}
