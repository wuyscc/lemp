package helper

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/resolver"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

var update = flag.Bool("update", false, "rewrite golden files")

const testHash = "$2a$10$abcdefghijklmnopqrstuuMTeyZ6dWPrwdlL.mMd0kIbQ4bQGW4m."

// --- golden templates ---

func layoutServer(t *testing.T, envFile string) *Server {
	t.Helper()
	e, err := state.Load("../../../testdata/" + envFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg := ConfigFor(e)
	cfg.Runner = &fakeExec{}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", "golden", name)
	if *update {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(got), 0o644)
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s mismatch:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

func TestTemplatesGolden(t *testing.T) {
	for layout, envFile := range map[string]string{"debian": "env.json", "rhel": "env-rhel.json"} {
		t.Run(layout, func(t *testing.T) {
			s := layoutServer(t, envFile)
			exEntry := isolation.Entry{Domain: "example.com", ID: "00112233", User: "s_example_com"}
			exPaths, _ := isolation.PathsFor("", "example.com")
			stEntry := isolation.Entry{Domain: "static.example.com", ID: "44556677", User: "s_static_example_com"}
			stPaths, _ := isolation.PathsFor("", "static.example.com")
			v, err := s.renderVhost(rpc.VhostArgs{Domain: "example.com", PHP: "8.3", Root: "public",
				Redirects: []rpc.Redirect{{From: "/old", To: "/new", Code: 301}, {From: "/blog", To: "https://blog.example.org/a?b=1&c=2", Code: 302}},
				BasicAuth: &rpc.BasicAuth{User: "admin", Hash: testHash}}, "example.com", site.Vhost{}, "", &s.cfg.PHP[0], exEntry, exPaths)
			if err != nil {
				t.Fatal(err)
			}
			golden(t, layout+"/vhost-php.conf", v)

			v, err = s.renderVhost(rpc.VhostArgs{Domain: "static.example.com", SSL: true}, "static.example.com", site.Vhost{}, "/etc/letsencrypt/live/static.example.com", nil, stEntry, stPaths)
			if err != nil {
				t.Fatal(err)
			}
			golden(t, layout+"/vhost-static-ssl.conf", v)

			v, err = s.renderVhost(rpc.VhostArgs{Domain: "example.com", PHP: "8.3", SSL: true,
				Redirects: []rpc.Redirect{{From: "/old", To: "/new", Code: 301}}, BasicAuth: &rpc.BasicAuth{User: "admin", Hash: testHash}},
				"example.com", site.Vhost{}, "/etc/letsencrypt/live/example.com", &s.cfg.PHP[0], exEntry, exPaths)
			if err != nil {
				t.Fatal(err)
			}
			golden(t, layout+"/vhost-php-ssl-auth.conf", v)

			// Replacing an installer vhost keeps its type; the installer's PHP snippet is included.
			s.cfg.NginxDir = t.TempDir()
			os.MkdirAll(filepath.Join(s.cfg.NginxDir, "snippets"), 0o755)
			os.WriteFile(filepath.Join(s.cfg.NginxDir, "snippets", "meow-php.conf"), []byte("x"), 0o644)
			v, err = s.renderVhost(rpc.VhostArgs{Domain: "example.com", PHP: "8.3", Root: "public"}, "example.com www.example.com",
				site.Vhost{Meow: true, Type: "wordpress", Names: []string{"example.com", "www.example.com"}}, "", &s.cfg.PHP[0], exEntry, exPaths)
			if err != nil {
				t.Fatal(err)
			}
			golden(t, layout+"/vhost-wordpress-www-snippet.conf", strings.ReplaceAll(v, s.cfg.NginxDir, "/etc/nginx/conf.d"))

			for _, pm := range rpc.PMs {
				p, err := s.renderPool(rpc.PoolArgs{Domain: "example.com", PHP: "8.3", PM: pm, MaxChildren: 10,
					Ini: map[string]int{"memory_limit": 256, "max_execution_time": 60}}, &s.cfg.PHP[0], exEntry, exPaths)
				if err != nil {
					t.Fatal(err)
				}
				golden(t, layout+"/pool-"+pm+".conf", p)
			}

			ini, err := render("php.ini.tmpl", site.PoolIniPairs(map[string]int{"upload_max_filesize": 64, "post_max_size": 72, "max_input_vars": 3000}))
			if err != nil {
				t.Fatal(err)
			}
			golden(t, layout+"/php.ini", ini)
		})
	}
}

// --- fixture with real temp dirs and a fake executor ---

type siteFix struct {
	s                            *Server
	fx                           *fakeExec
	base, nginx, htpasswd, www   string
	pool, ini, outside, sessions string
}

func newSiteFix(t *testing.T) *siteFix {
	t.Helper()
	base := t.TempDir()
	f := &siteFix{base: base, nginx: filepath.Join(base, "nginx", "conf.d"), htpasswd: filepath.Join(base, "nginx", "lemp-htpasswd"),
		www: filepath.Join(base, "www"), pool: filepath.Join(base, "php", "pool.d"), ini: filepath.Join(base, "php", "conf.d"),
		outside: filepath.Join(base, "outside"), sessions: filepath.Join(base, "sessions")}
	for _, d := range []string{f.nginx, f.htpasswd, f.www, f.pool, f.ini, f.outside, f.sessions, filepath.Join(base, "etc/meow-lemp")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dom := range []string{"example.com", "other.example.com", "static.example.com", "other-site.example.org", "bad.example.com", "new.example.com", "b.example.com", "inst.com", "evil.com", "rel.com", "file.com"} {
		p, _ := isolation.PathsFor(base, dom)
		for _, d := range []string{p.Code, p.NginxConf, p.NginxLogs, p.PHPLogs, p.Tmp, p.Sessions} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := isolation.RegistryAt(base).Put(isolation.Entry{
			Domain: dom, ID: "00112233", User: isolation.DefaultUser(dom),
			UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive,
		}); err != nil {
			t.Fatal(err)
		}
	}
	opcache := "opcache.validate_permission=1\nopcache.validate_root=1\nopcache.restrict_api=" + isolation.OPcacheAPIDir + "\n"
	if err := os.WriteFile(filepath.Join(f.ini, "99-meow-isolation.ini"), []byte(opcache), 0o644); err != nil {
		t.Fatal(err)
	}
	f.fx = &fakeExec{out: map[string][]byte{}, fail: map[string]error{}}
	s, err := New(Config{
		Root:        base,
		AllowedUIDs: []uint32{uint32(os.Getuid())},
		Units:       []string{"nginx", "php8.3-fpm"},
		Roots:       []string{f.www},
		NginxDir:    f.nginx, HtpasswdDir: f.htpasswd, CertDir: filepath.Join(base, "nginx", "lemp-certs"),
		WebUser: isolation.WebUser, WebUID: os.Getuid(), WebGID: os.Getgid(),
		PHP:    []state.PHP{{Ver: "8.3", FPMService: "php8.3-fpm", FPMBin: "/usr/sbin/php-fpm8.3", PoolDir: f.pool, IniDir: f.ini, SockDir: "/run/php"}},
		Runner: f.fx,

		LookupHost: resolver.Static().LookupHost,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.s = s
	return f
}

func readOr(p, def string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return def
	}
	return string(b)
}

var (
	nginxOK = []call{{"nginx", "-t"}, {"systemctl", "reload", "--", "nginx"}}
	fpmOK   = []call{{"/usr/sbin/php-fpm8.3", "-t"}, {"systemctl", "reload", "--", "php8.3-fpm"}}
)

func TestWriteVhost(t *testing.T) {
	f := newSiteFix(t)
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", PHP: "8.3", Root: "public/web",
		BasicAuth: &rpc.BasicAuth{User: "admin", Hash: testHash}}), "")
	if !reflect.DeepEqual(f.fx.calls, nginxOK) {
		t.Fatalf("calls %v", f.fx.calls)
	}
	conf := readOr(filepath.Join(f.nginx, "example.com.conf"), "")
	exPaths, _ := isolation.PathsFor(f.base, "example.com")
	for _, want := range []string{"root " + exPaths.Code + "/public/web;", "fastcgi_pass unix:/run/php/meow-00112233-83.sock;",
		"auth_basic_user_file " + f.htpasswd + "/example.com;", "access_log " + filepath.Join(exPaths.NginxLogs, "access.log") + " meow_json buffer=32k flush=5s;"} {
		if !strings.Contains(conf, want) {
			t.Errorf("vhost lacks %q:\n%s", want, conf)
		}
	}
	assertFile(t, filepath.Join(f.htpasswd, "example.com"), "admin:"+testHash+"\n", 0o640)
	if fi, err := os.Stat(filepath.Join(exPaths.Code, "public", "web")); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o750 {
		t.Fatalf("doc root: %v %v", fi, err)
	}

	// Turning basic auth off removes the htpasswd file.
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com"}), "")
	if _, err := os.Stat(filepath.Join(f.htpasswd, "example.com")); err == nil {
		t.Fatal("htpasswd left behind")
	}
}

func TestWriteVhostRollsBackOnTestFailure(t *testing.T) {
	f := newSiteFix(t)
	conf := filepath.Join(f.nginx, "example.com.conf")
	auth := filepath.Join(f.htpasswd, "example.com")
	os.WriteFile(conf, []byte(managedConf), 0o644)
	os.WriteFile(auth, []byte("old:auth\n"), 0o640)
	f.fx.fail["nginx -t"] = errors.New("exit status 1")
	f.fx.out["nginx -t"] = []byte("nginx: [emerg] something")

	r := do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", PHP: "8.3"})
	wantCode(t, r, rpc.CodeNginxTestFailed)
	if !strings.Contains(r.Error.Message, "emerg") {
		t.Errorf("message %q", r.Error.Message)
	}
	assertFile(t, conf, managedConf, 0o644)
	assertFile(t, auth, "old:auth\n", 0o640)
	if len(f.fx.calls) != 1 {
		t.Fatalf("reloaded after failed test: %v", f.fx.calls)
	}

	// A brand-new vhost is removed again.
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "new.example.com", BasicAuth: &rpc.BasicAuth{User: "a", Hash: testHash}}), rpc.CodeNginxTestFailed)
	for _, p := range []string{filepath.Join(f.nginx, "new.example.com.conf"), filepath.Join(f.htpasswd, "new.example.com")} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s left behind", p)
		}
	}
}

func TestWriteVhostRollsBackOnReloadFailure(t *testing.T) {
	f := newSiteFix(t)
	f.fx.fail["systemctl reload -- nginx"] = errors.New("exit status 1")
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com"}), rpc.CodeExecFailed)
	if _, err := os.Stat(filepath.Join(f.nginx, "example.com.conf")); err == nil {
		t.Fatal("vhost left behind after failed reload")
	}
}

func TestSiteServingSwitchRestoresPoolAndVhostOnLateReloadFailure(t *testing.T) {
	f := newSiteFix(t)
	const domain = "example.com"
	oldPHP := f.s.cfg.PHP[0]
	oldPHP.Ver, oldPHP.FPMBin, oldPHP.FPMService = "8.2", "/usr/sbin/php-fpm8.2", "php8.2-fpm"
	oldPHP.PoolDir = t.TempDir()
	f.s.cfg.PHP = append(f.s.cfg.PHP, oldPHP)
	oldPool := filepath.Join(oldPHP.PoolDir, site.PoolName(domain))
	newPool := filepath.Join(f.pool, site.PoolName(domain))
	vhost := filepath.Join(f.nginx, domain+".conf")
	oldConf := strings.Replace(managedConf, "php=8.3", "php=8.2", 1)
	if err := os.WriteFile(vhost, []byte(oldConf), 0o644); err != nil {
		t.Fatal(err)
	}
	const oldBody = "[meow-example.com]\n"
	if err := os.WriteFile(oldPool, []byte(oldBody), 0o644); err != nil {
		t.Fatal(err)
	}

	var reloads []string
	failOnce := true
	f.fx.on = func(c call) ([]byte, error, bool) {
		if len(c) != 4 || c[0] != "systemctl" || c[1] != "reload" {
			return nil, nil, false
		}
		reloads = append(reloads, c[3])
		if c[3] == oldPHP.FPMService && failOnce {
			failOnce = false
			return nil, errors.New("old pool reload failed"), true
		}
		return nil, nil, false
	}
	args := rpc.SiteServingArgs{
		Domain: domain,
		Vhost:  &rpc.VhostArgs{Domain: domain, PHP: "8.3"},
		Pool:   &rpc.PoolArgs{Domain: domain, PHP: "8.3", PM: "ondemand", MaxChildren: 5},
	}
	wantCode(t, do(f.s, rpc.ActionSiteServing, args), rpc.CodeExecFailed)
	if want := []string{"php8.3-fpm", "nginx", "php8.2-fpm", "php8.2-fpm", "nginx", "php8.3-fpm"}; !reflect.DeepEqual(reloads, want) {
		t.Fatalf("reloads = %v, want %v", reloads, want)
	}
	assertFile(t, oldPool, oldBody, 0o644)
	assertFile(t, vhost, oldConf, 0o644)
	if _, err := os.Stat(newPool); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new pool after rollback: %v", err)
	}

	reloads = nil
	wantCode(t, do(f.s, rpc.ActionSiteServing, args), "")
	if want := []string{"php8.3-fpm", "nginx", "php8.2-fpm"}; !reflect.DeepEqual(reloads, want) {
		t.Fatalf("reloads after retry = %v, want %v", reloads, want)
	}
	if _, err := os.Stat(oldPool); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old pool after retry: %v", err)
	}
	for _, file := range []string{newPool, vhost} {
		if !strings.Contains(readOr(file, ""), "/run/php/meow-00112233-83.sock") {
			t.Errorf("%s does not reference the new socket", file)
		}
	}
}

func TestDeleteVhost(t *testing.T) {
	f := newSiteFix(t)
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{Domain: "example.com"}), "")
	if len(f.fx.calls) != 0 {
		t.Fatalf("nothing to delete but ran %v", f.fx.calls)
	}
	conf := filepath.Join(f.nginx, "example.com.conf")
	os.WriteFile(conf, []byte(managedConf), 0o644)
	f.fx.fail["nginx -t"] = errors.New("exit status 1")
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{Domain: "example.com"}), rpc.CodeNginxTestFailed)
	assertFile(t, conf, managedConf, 0o644)

	delete(f.fx.fail, "nginx -t")
	f.fx.calls = nil
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{Domain: "example.com"}), "")
	if _, err := os.Stat(conf); err == nil || !reflect.DeepEqual(f.fx.calls, nginxOK) {
		t.Fatalf("not deleted / calls %v", f.fx.calls)
	}
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{Domain: "../nginx"}), rpc.CodeInvalidArgs)
}

const (
	managedConf = "# meow-lemp: type=php php=8.3\n# root: /var/www/example.com\n" + site.ManagedMark + "\nserver {}\n"
	meowConf    = "# meow-lemp: type=wordpress php=8.3\n# root: /var/www/example.com\nserver {\n    listen 80;\n    server_name example.com www.example.com;\n    root /var/www/example.com/public;\n}\n"
)

// The panel never clobbers a vhost it does not own: foreign files and installer
// vhosts are refused; an installer vhost is replaced only when adopted.
func TestVhostOwnership(t *testing.T) {
	f := newSiteFix(t)
	conf := filepath.Join(f.nginx, "example.com.conf")
	for name, body := range map[string]string{"foreign": "server { listen 80; }\n", "installer": meowConf} {
		os.WriteFile(conf, []byte(body), 0o644)
		f.fx.calls = nil
		wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com"}), rpc.CodeConflict)
		wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{Domain: "example.com"}), rpc.CodeConflict)
		assertFile(t, conf, body, 0o644)
		if len(f.fx.calls) != 0 {
			t.Fatalf("%s: exec %v", name, f.fx.calls)
		}
	}
	// adopt does not override a foreign file
	os.WriteFile(conf, []byte("server {}\n"), 0o644)
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", Adopt: true}), rpc.CodeConflict)
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{Domain: "example.com", Adopt: true}), rpc.CodeConflict)

	// adopting an installer vhost re-renders it in the shared format
	os.WriteFile(conf, []byte(meowConf), 0o644)
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", PHP: "8.3", Root: "public", Adopt: true}), "")
	exPaths, _ := isolation.PathsFor(f.base, "example.com")
	got := readOr(conf, "")
	for _, want := range []string{"# meow-lemp: type=wordpress php=8.3\n# root: " + exPaths.Code + "\n" + site.ManagedMark,
		"server_name example.com www.example.com;"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	// now it is the panel's: later writes need no adopt, and a removal works
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", PHP: "8.3", Root: "public"}), "")
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{Domain: "example.com"}), "")
	if _, err := os.Stat(conf); err == nil {
		t.Fatal("not deleted")
	}

	// adopt deletes an installer vhost
	os.WriteFile(conf, []byte(meowConf), 0o644)
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{Domain: "example.com", Adopt: true}), "")
	if _, err := os.Stat(conf); err == nil {
		t.Fatal("adopted vhost not deleted")
	}
}

// The header must stay readable by the installer (modules/vhost.sh): line 1
// "# meow-lemp: type= php=", "# root: BASE" before the first non-comment line.
func TestVhostHeaderMatchesInstaller(t *testing.T) {
	f := newSiteFix(t)
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", PHP: "8.3", Root: "public"}), "")
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "static.example.com"}), "")
	head := func(d string) string {
		return strings.Join(strings.Split(readOr(filepath.Join(f.nginx, d+".conf"), ""), "\n")[:3], "\n")
	}
	exPaths, _ := isolation.PathsFor(f.base, "example.com")
	stPaths, _ := isolation.PathsFor(f.base, "static.example.com")
	if want := "# meow-lemp: type=php php=8.3\n# root: " + exPaths.Code + "\n" + site.ManagedMark; !strings.HasPrefix(head("example.com"), want) {
		t.Fatalf("header:\n%s", head("example.com"))
	}
	if !strings.HasPrefix(head("static.example.com"), "# meow-lemp: type=static php=-\n# root: "+stPaths.Code+"\n") {
		t.Fatalf("header:\n%s", head("static.example.com"))
	}
	v := site.Parse(readOr(filepath.Join(f.nginx, "example.com.conf"), ""))
	if !v.Meow || !v.Managed || v.Type != "php" || v.PHP != "8.3" || v.Base != exPaths.Code || v.DocRoot != exPaths.Code+"/public" {
		t.Fatalf("%+v", v)
	}
}

func TestSiteScan(t *testing.T) {
	f := newSiteFix(t)
	reg := isolation.RegistryAt(f.base)
	regSite := func(dom string) isolation.Paths {
		p, _ := isolation.PathsFor(f.base, dom)
		reg.Put(isolation.Entry{Domain: dom, ID: "00112233", User: isolation.DefaultUser(dom), UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive})
		return p
	}
	wpP := regSite("wp.example.com")
	oldP := regSite("old.example.com")
	_ = regSite("custom.example.com")
	oldphpP := regSite("oldphp.example.com")
	_ = regSite("odd.example.com")
	larP := regSite("lar.example.com")
	phpP := regSite("php.example.com")

	w := func(name, body string) { os.WriteFile(filepath.Join(f.nginx, name), []byte(body), 0o644) }
	php := func(typ, ver, root, extra string) string {
		return "# meow-lemp: type=" + typ + " php=" + ver + "\n" + root + "server {\n    server_name x;\n" + extra + "}\n"
	}
	w("wp.example.com.conf", "# meow-lemp: type=wordpress php=8.3\n# root: "+wpP.Code+"\nserver {\n    listen 80;\n    listen 443 ssl;\n    server_name wp.example.com www.wp.example.com;\n    root "+wpP.Code+"/public;\n}\n")
	w("old.example.com.conf", php("static", "-", "", "    root "+oldP.Code+"/public;\n")) // no "# root:" line: default base
	w("custom.example.com.conf", php("php", "8.3", "# root: /srv/custom\n", "    root /srv/custom/public;\n"))
	w("oldphp.example.com.conf", php("php", "7.4", "", "    root "+oldphpP.Code+"/public;\n"))
	w("odd.example.com.conf", php("php", "8.3", "", "    root /var/elsewhere;\n"))
	w("lar.example.com.conf", php("laravel", "8.3", "# root: "+larP.Code+"\n", "    root "+larP.Code+"/public;\n"))
	w("php.example.com.conf", php("php", "8.3", "# root: "+phpP.Code+"\n", "    root "+phpP.Code+";\n"))
	// The unregistered site is skipped.
	w("unreg.example.com.conf", php("php", "8.3", "# root: /var/www/unreg.example.com\n", "    root /var/www/unreg.example.com;\n"))
	w("mine.example.com.conf", managedConf)                  // the panel's own
	w("panel.example.com.conf", php("panel", "-", "", ""))   // not a site type
	w("foreign.example.com.conf", "server { listen 80; }\n") // not the installer's
	w("00-lemp.conf", "worker_connections 1;\n")
	w("README", "x")
	var res rpc.SiteScanResult
	r := do(f.s, rpc.ActionSiteScan, nil)
	wantCode(t, r, "")
	json.Unmarshal(r.Data, &res)
	want := []rpc.ScannedSite{
		{HostID: "00112233", Domain: "custom.example.com", User: "s_custom_example_com_4cb1928379", Dir: filepath.Join(f.base, "meow/custom.example.com"), Type: "php", PHP: "8.3", Reason: "site directory is outside the site folder", HTTPPort: 80, HTTPSPort: 443},
		{HostID: "00112233", Domain: "lar.example.com", User: "s_lar_example_com_c099b00785", Dir: larP.Base, Type: "laravel", PHP: "8.3", Root: "public", Importable: true, HTTPPort: 80, HTTPSPort: 443},
		{HostID: "00112233", Domain: "odd.example.com", User: "s_odd_example_com_3b71d963f5", Dir: filepath.Join(f.base, "meow/odd.example.com"), Type: "php", PHP: "8.3", Reason: "document root is outside the site directory", HTTPPort: 80, HTTPSPort: 443},
		{HostID: "00112233", Domain: "old.example.com", User: "s_old_example_com_419eb41613", Dir: oldP.Base, Type: "static", Root: "public", Importable: true, HTTPPort: 80, HTTPSPort: 443},
		{HostID: "00112233", Domain: "oldphp.example.com", User: "s_oldphp_example_com_1c1702b1ea", Dir: oldphpP.Base, Type: "php", PHP: "7.4", Reason: "PHP 7.4 is not installed", HTTPPort: 80, HTTPSPort: 443},
		{HostID: "00112233", Domain: "php.example.com", User: "s_php_example_com_8a12be14a7", Dir: phpP.Base, Type: "php", PHP: "8.3", Root: "", Importable: true, HTTPPort: 80, HTTPSPort: 443},
		{HostID: "00112233", Domain: "wp.example.com", User: "s_wp_example_com_5f1804e4f6", Dir: wpP.Base, Type: "wordpress", PHP: "8.3", Root: "public", SSL: true, HTTPPort: 80, HTTPSPort: 443, Importable: true},
	}
	if !reflect.DeepEqual(res.Sites, want) {
		t.Fatalf("got  %+v\nwant %+v", res.Sites, want)
	}
	if len(f.fx.calls) != 0 {
		t.Fatalf("scan ran %v", f.fx.calls)
	}
	wantCode(t, f.s.Handle(ctx5(t), rpc.Request{Action: rpc.ActionSiteScan, Args: json.RawMessage(`{"dir":"/etc"}`)}), rpc.CodeInvalidArgs)
}

func TestWritePoolAndRollback(t *testing.T) {
	f := newSiteFix(t)
	vhost := &rpc.VhostArgs{Domain: "example.com", PHP: "8.3"}
	pool := &rpc.PoolArgs{Domain: "example.com", PHP: "8.3", PM: "ondemand", MaxChildren: 5, Ini: map[string]int{"memory_limit": 128}}
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{Domain: "example.com", Vhost: vhost, Pool: pool}), "")
	wantCalls := []call{
		{"/usr/sbin/php-fpm8.3", "-t"},
		{"nginx", "-t"},
		{"systemctl", "reload", "--", "php8.3-fpm"},
		{"systemctl", "reload", "--", "nginx"},
	}
	if !reflect.DeepEqual(f.fx.calls, wantCalls) {
		t.Fatalf("calls %v, want %v", f.fx.calls, wantCalls)
	}
	p := filepath.Join(f.pool, "meow-example.com.conf")
	exPaths, _ := isolation.PathsFor(f.base, "example.com")
	conf := readOr(p, "")
	for _, want := range []string{"[meow-example.com]", "user = s_example_com", "listen = /run/php/meow-00112233-83.sock",
		"php_admin_value[open_basedir] = " + exPaths.Code + "/:" + exPaths.Tmp + "/:" + exPaths.Sessions + "/",
		"php_admin_value[session.save_path] = " + exPaths.Sessions + "\n", "php_admin_value[memory_limit] = 128M"} {
		if !strings.Contains(conf, want) {
			t.Errorf("pool lacks %q:\n%s", want, conf)
		}
	}

	f.fx.fail["/usr/sbin/php-fpm8.3 -t"] = errors.New("exit status 78")
	pool.MaxChildren = 50
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{Domain: "example.com", Vhost: vhost, Pool: pool}), rpc.CodePHPTestFailed)
	if readOr(p, "") != conf {
		t.Fatal("pool not restored after failed php-fpm -t")
	}
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{Domain: "example.com", PreviousPHP: "8.3"}), rpc.CodePHPTestFailed)
	if readOr(p, "") != conf {
		t.Fatal("pool not restored after failed delete")
	}
	delete(f.fx.fail, "/usr/sbin/php-fpm8.3 -t")
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{Domain: "example.com", PreviousPHP: "8.3"}), "")
	if _, err := os.Stat(p); err == nil {
		t.Fatal("pool not deleted")
	}
}

func TestWriteIni(t *testing.T) {
	f := newSiteFix(t)
	p := filepath.Join(f.ini, IniFile)
	wantCode(t, do(f.s, rpc.ActionPHPWriteIni, rpc.IniArgs{PHP: "8.3", Ini: map[string]int{"post_max_size": 72, "memory_limit": 512}}), "")
	assertFile(t, p, "; Managed by meow-panel; manual edits are overwritten.\nmemory_limit = 512M\npost_max_size = 72M\n", 0o644)
	wantCode(t, do(f.s, rpc.ActionPHPWriteIni, rpc.IniArgs{PHP: "8.3"}), "")
	if _, err := os.Stat(p); err == nil {
		t.Fatal("empty ini should remove the drop-in")
	}
	if !reflect.DeepEqual(f.fx.calls, append(fpmOK, fpmOK...)) {
		t.Fatalf("calls %v", f.fx.calls)
	}
}

// --- hostile input ---

func TestVhostRejectsHostileInput(t *testing.T) {
	f := newSiteFix(t)
	ok := rpc.VhostArgs{Domain: "example.com"}
	var cases []rpc.VhostArgs
	for _, d := range []string{"", "Example.com", "example.com\n", "example.com;", "ex}ample.com", "$host.com", "../etc",
		"exa mple.com", "exämple.com", "example.com\x00", "example", ".example.com", "-a.com", "a-.com", "a..com",
		"example.com.", "*.example.com", "a_b.com", "x.c", strings.Repeat("a", 61) + ".com", "example.com/../../etc"} {
		cases = append(cases, rpc.VhostArgs{Domain: d})
	}
	for _, r := range []string{"../x", "a/../../b", "/abs", ".hidden", "a/.", "a;b", "a b", "a\nb", "a/./b", "a{b}", "$x",
		"a//b", "a/", "ä", "a\x00", strings.Repeat("a/", 9) + "a"} {
		cases = append(cases, rpc.VhostArgs{Domain: "example.com", Root: r})
	}
	for _, from := range []string{"", "a", "/a;", "/a b", "/a\nreturn 200 x", "/a/../b", "/..", "/a/.", "/a$host", "/{", "/a}",
		"/ä", "//x", "/a#b", "/a'b", `/a"b`, "/a\\b", "/a?b", "/a\tb", "/a\x00"} {
		cases = append(cases, rpc.VhostArgs{Domain: "example.com", Redirects: []rpc.Redirect{{From: from, To: "/b", Code: 301}}})
	}
	for _, to := range []string{"", "javascript:alert(1)", "https://x.com/a;b", "https://x.com/$host", "https://X.com/",
		"http://x.com/ a", "ftp://x.com", "https://x.com/a\n", "https://x.com/a#b", `https://x.com/"`, "https://user@x.com",
		"https://x.com/{", "//evil.com", "https://x.com/a\r\nX: y", "https://x.com:99999999/", "https://x.com/\\"} {
		cases = append(cases, rpc.VhostArgs{Domain: "example.com", Redirects: []rpc.Redirect{{From: "/a", To: to, Code: 301}}})
	}
	for _, code := range []int{0, 200, 307, 444} {
		cases = append(cases, rpc.VhostArgs{Domain: "example.com", Redirects: []rpc.Redirect{{From: "/a", To: "/b", Code: code}}})
	}
	cases = append(cases,
		rpc.VhostArgs{Domain: "example.com", Redirects: []rpc.Redirect{{From: "/a", To: "/b", Code: 301}, {From: "/a", To: "/c", Code: 301}}},
		rpc.VhostArgs{Domain: "example.com", Redirects: make([]rpc.Redirect, rpc.MaxRedirects+1)},
		rpc.VhostArgs{Domain: "example.com", PHP: "9.9"},
		rpc.VhostArgs{Domain: "example.com", PHP: "8.3;"},
		rpc.VhostArgs{Domain: "example.com", BasicAuth: &rpc.BasicAuth{User: "a:b", Hash: testHash}},
		rpc.VhostArgs{Domain: "example.com", BasicAuth: &rpc.BasicAuth{User: "a\nb", Hash: testHash}},
		rpc.VhostArgs{Domain: "example.com", BasicAuth: &rpc.BasicAuth{User: "", Hash: testHash}},
		rpc.VhostArgs{Domain: "example.com", BasicAuth: &rpc.BasicAuth{User: "a", Hash: "plaintext"}},
		rpc.VhostArgs{Domain: "example.com", BasicAuth: &rpc.BasicAuth{User: "a", Hash: testHash + "\nb:" + testHash}},
	)
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, ok), "") // baseline accepted
	f.fx.calls = nil
	for _, c := range cases {
		t.Run(fmt.Sprintf("%q", fmt.Sprint(c)), func(t *testing.T) { wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, c), rpc.CodeInvalidArgs) })
	}
	for _, raw := range []string{`{"domain":"example.com","content":"server{}"}`, `{"domain":"example.com","include":"/etc/x"}`,
		`{"domain":"example.com","access_log":"/etc/passwd"}`} {
		wantCode(t, f.s.Handle(t.Context(), rpc.Request{Action: rpc.ActionNginxWriteVhost, Args: []byte(raw)}), rpc.CodeInvalidArgs)
	}
	if len(f.fx.calls) != 0 {
		t.Fatalf("exec after invalid args: %v", f.fx.calls)
	}
	ents, _ := os.ReadDir(f.nginx)
	if len(ents) != 1 {
		t.Fatalf("files written for invalid args: %v", ents)
	}
	exPaths, _ := isolation.PathsFor(f.base, "example.com")
	if ents, _ := os.ReadDir(exPaths.Code); len(ents) != 0 {
		t.Fatalf("dirs created for invalid args: %v", ents)
	}
}

func TestPoolAndIniRejectHostileInput(t *testing.T) {
	f := newSiteFix(t)
	good := rpc.PoolArgs{Domain: "example.com", PHP: "8.3", PM: "dynamic", MaxChildren: 5}
	mod := func(fn func(*rpc.PoolArgs)) rpc.PoolArgs { a := good; fn(&a); return a }
	for _, a := range []rpc.PoolArgs{
		mod(func(a *rpc.PoolArgs) { a.Domain = "example.com]\n[evil" }),
		mod(func(a *rpc.PoolArgs) { a.Domain = "../x.com" }),
		mod(func(a *rpc.PoolArgs) { a.PHP = "7.4" }),
		mod(func(a *rpc.PoolArgs) { a.PHP = "" }),
		mod(func(a *rpc.PoolArgs) { a.PM = "static\nuser = root" }),
		mod(func(a *rpc.PoolArgs) { a.PM = "" }),
		mod(func(a *rpc.PoolArgs) { a.MaxChildren = 0 }),
		mod(func(a *rpc.PoolArgs) { a.MaxChildren = rpc.MaxChildren + 1 }),
		mod(func(a *rpc.PoolArgs) { a.Ini = map[string]int{"open_basedir": 1} }),
		mod(func(a *rpc.PoolArgs) { a.Ini = map[string]int{"disable_functions": 1} }),
		mod(func(a *rpc.PoolArgs) { a.Ini = map[string]int{"memory_limit": -1} }),
		mod(func(a *rpc.PoolArgs) { a.Ini = map[string]int{"memory_limit": 1 << 30} }),
		mod(func(a *rpc.PoolArgs) { a.Ini = map[string]int{"memory_limit\nuser": 128} }),
	} {
		wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{
			Domain: a.Domain,
			Vhost:  &rpc.VhostArgs{Domain: a.Domain, PHP: a.PHP},
			Pool:   &a,
		}), rpc.CodeInvalidArgs)
	}
	for _, a := range []rpc.IniArgs{
		{PHP: "8.4", Ini: map[string]int{"memory_limit": 128}},
		{PHP: "8.3", Ini: map[string]int{"auto_prepend_file": 1}},
		{PHP: "8.3", Ini: map[string]int{"max_execution_time": 0}},
	} {
		wantCode(t, do(f.s, rpc.ActionPHPWriteIni, a), rpc.CodeInvalidArgs)
	}
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{Domain: "../x", PreviousPHP: "8.3"}), rpc.CodeInvalidArgs)
	if ents, _ := os.ReadDir(f.sessions); len(ents) != 0 {
		t.Fatalf("session dirs created for invalid args: %v", ents)
	}
	wantCode(t, f.s.Handle(t.Context(), rpc.Request{Action: rpc.ActionSiteServing,
		Args: []byte(`{"domain":"example.com","vhost":{"domain":"example.com","php":"8.3"},"pool":{"domain":"example.com","php":"8.3","pm":"static","max_children":2,"listen":"0.0.0.0:9000"}}`)}), rpc.CodeInvalidArgs)
	if len(f.fx.calls) != 0 {
		t.Fatalf("exec after invalid args: %v", f.fx.calls)
	}
}

// --- jail and symlinks ---

func TestDocRootCannotEscapeSitesRoot(t *testing.T) {
	f := newSiteFix(t)
	evilPaths, _ := isolation.PathsFor(f.base, "evil.com")
	relPaths, _ := isolation.PathsFor(f.base, "rel.com")
	filePaths, _ := isolation.PathsFor(f.base, "file.com")
	os.Symlink(f.outside, filepath.Join(evilPaths.Code, "public"))    // absolute
	os.Symlink("../outside", filepath.Join(relPaths.Code, "public"))  // relative escape
	os.WriteFile(filepath.Join(filePaths.Code, "public"), nil, 0o644) // not a dir
	for _, d := range []string{"evil.com", "rel.com"} {
		wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: d, Root: "public"}), rpc.CodePathEscape)
	}
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "file.com", Root: "public"}), rpc.CodeInvalidArgs)
	if ents, _ := os.ReadDir(f.outside); len(ents) != 0 {
		t.Fatalf("created outside sites root: %v", ents)
	}
	if len(f.fx.calls) != 0 {
		t.Fatal(f.fx.calls)
	}
}

func TestManagedFileSymlinkRefused(t *testing.T) {
	f := newSiteFix(t)
	victim := filepath.Join(f.outside, "victim")
	os.WriteFile(victim, []byte("orig"), 0o644)
	os.Symlink(victim, filepath.Join(f.nginx, "example.com.conf"))
	os.Symlink(victim, filepath.Join(f.pool, "meow-example.com.conf"))
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com"}), rpc.CodePathEscape)
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{Domain: "example.com"}), rpc.CodePathEscape)
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{
		Domain: "example.com",
		Vhost:  &rpc.VhostArgs{Domain: "example.com", PHP: "8.3"},
		Pool:   &rpc.PoolArgs{Domain: "example.com", PHP: "8.3", PM: "static", MaxChildren: 2},
	}), rpc.CodePathEscape)
	assertFile(t, victim, "orig", 0o644)
}

func TestWriteAtomicRefusesManagedDirs(t *testing.T) {
	f := newSiteFix(t)
	for _, p := range []string{
		filepath.Join(f.nginx, "example.com.conf"),
		filepath.Join(f.htpasswd, "example.com"),
		filepath.Join(f.pool, "lemp-example.com.conf"),
		filepath.Join(f.pool, "www.conf"),
		filepath.Join(f.ini, IniFile),
	} {
		wantCode(t, do(f.s, rpc.ActionFSWriteAtomic, rpc.WriteAtomicArgs{Path: p, Content: "x"}), rpc.CodePathEscape)
	}
	wantCode(t, do(f.s, rpc.ActionFSWriteAtomic, rpc.WriteAtomicArgs{Path: filepath.Join(f.www, "index.html"), Content: "x"}), "")
}

// --- sockets and sessions ---

func TestSocketPerVersion(t *testing.T) {
	s, err := New(Config{Runner: &fakeExec{}, WebUser: "nginx", PHP: []state.PHP{
		{Ver: "8.3", SockDir: "/run/php"}, {Ver: "8.2", SockDir: "/run/php"}}})
	if err != nil {
		t.Fatal(err)
	}
	e := isolation.Entry{Domain: "example.com", ID: "00112233", User: "s_example_com"}
	paths, _ := isolation.PathsFor("", "example.com")
	a, b := site.IsolatedSock(s.cfg.PHP[0].SockDir, s.cfg.PHP[0].Ver, e.ID), site.IsolatedSock(s.cfg.PHP[1].SockDir, s.cfg.PHP[1].Ver, e.ID)
	if a == b || a != "/run/php/meow-00112233-83.sock" {
		t.Fatalf("%s %s", a, b)
	}
	for _, php := range s.cfg.PHP {
		ver := php.Ver
		v, _ := s.renderVhost(rpc.VhostArgs{Domain: "example.com", PHP: ver}, "example.com", site.Vhost{}, "", &php, e, paths)
		p, _ := s.renderPool(rpc.PoolArgs{Domain: "example.com", PHP: ver, PM: "static", MaxChildren: 1}, &php, e, paths)
		sock := site.IsolatedSock(php.SockDir, php.Ver, e.ID)
		if !strings.Contains(v, "fastcgi_pass unix:"+sock+";") || !strings.Contains(p, "listen = "+sock+"\n") {
			t.Fatalf("vhost/pool socket mismatch for %s", ver)
		}
	}
}

func TestSocketPathLength(t *testing.T) {
	long := strings.Repeat("a", rpc.MaxDomainLen-4) + ".com"
	if !rpc.ValidDomain(long) || rpc.ValidDomain("a"+long) {
		t.Fatal("MaxDomainLen not enforced")
	}
	var phps []state.PHP
	for _, f := range []string{"env.json", "env-rhel.json"} {
		le, err := state.Load("../../../testdata/" + f)
		if err != nil {
			t.Fatal(err)
		}
		phps = append(phps, le.PHP...)
	}
	// Worst defaults: Remi layout with a two-digit minor version.
	rhel810, err := state.Load("../../../testdata/env-rhel.json")
	if err != nil {
		t.Fatal(err)
	}
	rhel810.PHP = []state.PHP{{Ver: "8.10", FPMService: "php810-php-fpm"}}
	b, _ := json.Marshal(rhel810)
	p := filepath.Join(t.TempDir(), "e.json")
	os.WriteFile(p, b, 0o600)
	if rhel810, err = state.Load(p); err != nil {
		t.Fatal(err)
	}
	for _, ph := range append(phps, rhel810.PHP...) {
		if n := len(site.IsolatedSock(ph.SockDir, ph.Ver, "00112233")); n > maxSockPath {
			t.Errorf("%s: %d bytes", ph.SockDir, n)
		}
	}
	// An overridden, too-long sock_dir is refused at startup.
	_, err = New(Config{Runner: &fakeExec{}, PHP: []state.PHP{{Ver: "8.3", SockDir: "/" + strings.Repeat("s", 40)}}})
	if err == nil {
		t.Fatal("accepted sock_dir that overflows the unix socket path")
	}
}

func vhostNames(t *testing.T, f *siteFix, domain string) []string {
	t.Helper()
	return site.Parse(readOr(filepath.Join(f.nginx, domain+".conf"), "")).Names
}

func TestVhostWWWAlias(t *testing.T) {
	f := newSiteFix(t)
	f.s.cfg.LookupHost = resolver.Static("www.example.com").LookupHost
	// A new vhost serves www only when it resolves.
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com"}), "")
	if got := vhostNames(t, f, "example.com"); !reflect.DeepEqual(got, []string{"example.com", "www.example.com"}) {
		t.Fatalf("resolving www: %v", got)
	}
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "other.example.com"}), "")
	if got := vhostNames(t, f, "other.example.com"); !reflect.DeepEqual(got, []string{"other.example.com"}) {
		t.Fatalf("missing www record: %v", got)
	}
	// WWW sets it; nil keeps what the vhost does.
	for _, step := range []struct {
		www  *bool
		want []string
	}{
		{new(false), []string{"example.com"}},
		{nil, []string{"example.com"}},
		{new(true), []string{"example.com", "www.example.com"}},
		{nil, []string{"example.com", "www.example.com"}},
	} {
		wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", WWW: step.www}), "")
		if got := vhostNames(t, f, "example.com"); !reflect.DeepEqual(got, step.want) {
			t.Fatalf("www=%v: %v, want %v", step.www, got, step.want)
		}
	}
}

type fakePortProbe struct {
	bindCalls []string
	waitCalls []int
	bindErr   error
	waitErr   error
}

func (p *fakePortProbe) checkBind(network, address string) error {
	p.bindCalls = append(p.bindCalls, network+" "+address)
	return p.bindErr
}

func (p *fakePortProbe) waitOpen(_ context.Context, field string, port int) error {
	p.waitCalls = append(p.waitCalls, port)
	if p.waitErr != nil {
		return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: field, Message: p.waitErr.Error()}
	}
	return nil
}

func TestSiteServingPortProbeAdapter(t *testing.T) {
	if _, ok := defaultPortProbe("/tmp/root").(noopPortProbe); !ok {
		t.Fatalf("defaultPortProbe(non-empty) = %T, want noopPortProbe", defaultPortProbe("/tmp/root"))
	}
	if _, ok := defaultPortProbe("").(netPortProbe); !ok {
		t.Fatalf("defaultPortProbe(\"\") = %T, want netPortProbe", defaultPortProbe(""))
	}

	f := newSiteFix(t)
	if _, ok := f.s.serving().ports.(noopPortProbe); !ok {
		t.Fatalf("f.s.serving().ports = %T, want noopPortProbe", f.s.serving().ports)
	}

	// 1. checkBind failure blocks before writing or reloading.
	probe := &fakePortProbe{bindErr: errors.New("address already in use")}
	srv := siteServing{s: f.s, ports: probe}
	err := srv.writeVhost(t.Context(), rpc.VhostArgs{Domain: "example.com", HTTPPort: 8080})
	var he *rpc.Error
	if !errors.As(err, &he) || he.Code != rpc.CodeInvalidArgs || he.Field != "http_port" {
		t.Fatalf("err = %v, want invalid_args/http_port", err)
	}
	if len(probe.bindCalls) == 0 || probe.bindCalls[0] != "tcp4 0.0.0.0:8080" {
		t.Fatalf("bindCalls = %v", probe.bindCalls)
	}
	if len(probe.waitCalls) != 0 {
		t.Fatalf("waitCalls = %v, want none on checkBind failure", probe.waitCalls)
	}
	if _, statErr := os.Stat(filepath.Join(f.nginx, "example.com.conf")); !os.IsNotExist(statErr) {
		t.Fatalf("vhost written despite checkBind failure: %v", statErr)
	}

	// 2. waitOpen failure rolls back the vhost and does not re-run waitOpen on rollback reload.
	f.fx.calls = nil
	probe = &fakePortProbe{waitErr: errors.New("listener did not open")}
	srv = siteServing{s: f.s, ports: probe}
	err = srv.apply(t.Context(), rpc.SiteServingArgs{
		Domain: "example.com",
		Vhost:  &rpc.VhostArgs{Domain: "example.com", HTTPPort: 8080},
	})
	if !errors.As(err, &he) || he.Code != rpc.CodeInvalidArgs || he.Field != "http_port" {
		t.Fatalf("err = %v, want invalid_args/http_port", err)
	}
	if !reflect.DeepEqual(probe.waitCalls, []int{8080}) {
		t.Fatalf("waitCalls = %v, want [8080] (once, not on rollback)", probe.waitCalls)
	}
	if _, statErr := os.Stat(filepath.Join(f.nginx, "example.com.conf")); !os.IsNotExist(statErr) {
		t.Fatalf("vhost not rolled back after waitOpen failure: %v", statErr)
	}
	wantReloads := 0
	for _, c := range f.fx.calls {
		if len(c) == 4 && c[0] == "systemctl" && c[1] == "reload" && c[3] == "nginx" {
			wantReloads++
		}
	}
	if wantReloads != 2 {
		t.Fatalf("nginx reloads = %d (calls: %v), want 2 (apply + rollback)", wantReloads, f.fx.calls)
	}

	// 3. Successful waitOpen commits the vhost.
	probe = &fakePortProbe{}
	srv = siteServing{s: f.s, ports: probe}
	if err := srv.writeVhost(t.Context(), rpc.VhostArgs{Domain: "example.com", HTTPPort: 8080}); err != nil {
		t.Fatalf("writeVhost: %v", err)
	}
	if !reflect.DeepEqual(probe.waitCalls, []int{8080}) {
		t.Fatalf("waitCalls = %v, want [8080]", probe.waitCalls)
	}
	if _, statErr := os.Stat(filepath.Join(f.nginx, "example.com.conf")); statErr != nil {
		t.Fatalf("vhost missing after success: %v", statErr)
	}
}
