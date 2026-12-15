package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"meow/internal/core/state"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
)

type stubDistro struct {
	pkg string
	err error
}

func (s stubDistro) InstalledPackages(_ context.Context) ([]string, error) {
	if s.pkg == "" {
		return nil, s.err
	}
	return []string{s.pkg}, s.err
}

// stubRunner answers systemctl and ss like the bash PATH stubs.
type stubRunner struct {
	svcName string // active service
	enabled string // enabled service
	port    string
	ssErr   error
	ssOut   string // overrides the default ss output when set
	mgrErr  error
}

func (r stubRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	switch c.Name {
	case "systemctl":
		if len(c.Args) > 0 && c.Args[0] == "show" {
			return sys.Result{}, r.mgrErr
		}
		if len(c.Args) == 3 && c.Args[1] == "--quiet" {
			if (c.Args[0] == "is-active" && c.Args[2] == r.svcName && r.svcName != "") ||
				(c.Args[0] == "is-enabled" && c.Args[2] == r.enabled && r.enabled != "") {
				return sys.Result{}, nil
			}
		}
		return sys.Result{ExitCode: 3}, &sys.ExitError{Cmd: c, Code: 3}
	case "ss":
		if r.ssErr != nil {
			return sys.Result{}, r.ssErr
		}
		out := r.ssOut
		if out == "" {
			out = "State Recv-Q Send-Q Local Peer\n"
			if r.port != "" {
				out += "LISTEN 0 511 0.0.0.0:" + r.port + " 0.0.0.0:*\n"
			}
		}
		return sys.Result{Stdout: []byte(out)}, nil
	}
	return sys.Result{}, nil
}

func setup(t *testing.T, pkg string, r stubRunner) (FreshChecker, string) {
	t.Helper()
	root := t.TempDir()
	return mk(root, pkg, r), root
}

func mk(root, pkg string, r stubRunner) FreshChecker {
	return FreshChecker{
		Distro: stubDistro{pkg: pkg},
		Svc:    svc.Manager{Runner: r},
		State:  state.Store{Root: root},
		Runner: r,
		Root:   root,
	}
}

func write(t *testing.T, root, p, s string) {
	t.Helper()
	full := filepath.Join(root, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantErr(t *testing.T, c FreshChecker, reasons ...string) {
	t.Helper()
	err := c.Check(context.Background())
	want := "meow install needs a fresh server. Found:"
	for _, r := range reasons {
		want += "\n    - " + r
	}
	if err == nil || err.Error() != want {
		t.Fatalf("got %v\nwant %q", err, want)
	}
}

func TestCleanServerPasses(t *testing.T) {
	c, _ := setup(t, "", stubRunner{})
	if err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestFreshInventory(t *testing.T) {
	script, err := os.ReadFile("../../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string][]string{
		"fresh_packages": freshPackages, "fresh_services": freshWebServices, "fresh_ports": freshWebPorts, "fresh_web_roots": freshWebRoots,
	} {
		line := key + "='" + strings.Join(want, " ") + "'"
		if !strings.Contains("\n"+string(script)+"\n", "\n"+line+"\n") {
			t.Errorf("standalone bootstrap inventory differs; expected %s", line)
		}
	}
}

func TestFreshServerEvidence(t *testing.T) {
	body, err := os.ReadFile("../../../tests/testdata/fresh-server.txt")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(body)), "\n") {
		fields := strings.Split(line, "|")
		if len(fields) != 3 {
			t.Fatalf("invalid fresh server fixture %q", line)
		}
		kind, evidence, want := fields[0], fields[1], fields[2]
		t.Run(kind+" "+evidence, func(t *testing.T) {
			var packages stubDistro
			var runner stubRunner
			root := t.TempDir()
			switch kind {
			case "package", "held":
				packages.pkg = evidence
			case "package-db":
				packages.err = errors.New("package database unavailable")
			case "systemd":
				runner.mgrErr = errors.New("systemd manager unavailable")
			case "service":
				runner.svcName = evidence
			case "proc":
				port, err := strconv.Atoi(evidence)
				if err != nil {
					t.Fatal(err)
				}
				runner.ssErr = errors.New("ss unavailable")
				write(t, root, "/proc/net/tcp", fmt.Sprintf("0: 00000000:%04X 00000000:0000 0A\n", port))
			case "unavailable":
				runner.ssErr = errors.New("ss unavailable")
			case "content", "checkpoint":
				write(t, root, evidence, "data")
			case "symlink":
				link := filepath.Join(root, evidence)
				if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(root, "missing-site"), link); err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatalf("unknown fixture kind %q", kind)
			}
			check := mk(root, "", runner)
			check.Distro = packages
			if err := check.Check(t.Context()); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestPackages(t *testing.T) {
	for _, p := range []string{"nginx", "apache2", "httpd", "mariadb*", "mysql*", "percona*", "php*"} {
		c, _ := setup(t, p, stubRunner{})
		wantErr(t, c, "package installed: "+p)
	}
}

func TestServiceActive(t *testing.T) {
	c, _ := setup(t, "", stubRunner{svcName: "apache2"})
	wantErr(t, c, "service active or enabled: apache2")
}

func TestEachServiceAloneActiveOrEnabled(t *testing.T) {
	for _, s := range []string{"nginx", "apache2", "httpd", "mariadb", "mysql", "mysqld", "php-fpm"} {
		for _, r := range []stubRunner{{svcName: s}, {enabled: s}} {
			c, _ := setup(t, "", r)
			wantErr(t, c, "service active or enabled: "+s)
		}
	}
}

func TestPorts(t *testing.T) {
	c, _ := setup(t, "", stubRunner{port: "443"})
	wantErr(t, c, "port 443 is listening")
	c, _ = setup(t, "", stubRunner{port: "80"})
	wantErr(t, c, "port 80 is listening")
}

func TestOtherPortOK(t *testing.T) {
	c, _ := setup(t, "", stubRunner{port: "8080"})
	if err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestListenerForms(t *testing.T) {
	hdr := "State Recv-Q Send-Q Local Peer\n"
	cases := []struct {
		name, out string
		want      []string
	}{
		{"v6", hdr + "LISTEN 0 511 [::]:80 [::]:*\n", []string{"port 80 is listening"}},
		{"star", hdr + "LISTEN 0 511 *:443 *:*\n", []string{"port 443 is listening"}},
		{"both", hdr + "LISTEN 0 1 0.0.0.0:443 x\nLISTEN 0 1 [::]:80 x\n", []string{"port 80 is listening", "port 443 is listening"}},
		{"8080", hdr + "LISTEN 0 1 0.0.0.0:8080 x\nLISTEN 0 1 0.0.0.0:1443 x\nLISTEN 0 1 0.0.0.0:180 x\n", nil},
		{"header only matches skipped", "LISTEN 0 1 0.0.0.0:80 x\n", nil},
		{"short line", hdr + "LISTEN 0 80\n", nil},
	}
	for _, tc := range cases {
		c, _ := setup(t, "", stubRunner{ssOut: tc.out})
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.want) == 0 {
				if err := c.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				return
			}
			wantErr(t, c, tc.want...)
		})
	}
}

func TestProcFallbackIgnoresEstablishedConnections(t *testing.T) {
	c, root := setup(t, "", stubRunner{ssErr: errors.New("exec: ss: not found")})
	write(t, root, "/proc/net/tcp", "0: 00000000:0050 00000000:0000 01\n")
	if err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	write(t, root, "/proc/net/tcp6", "0: 00000000000000000000000000000000:01BB 00000000000000000000000000000000:0000 0A\n")
	wantErr(t, c, "port 443 is listening")
}

func TestSsCommand(t *testing.T) {
	f := sys.NewFake()
	c, _ := setup(t, "", stubRunner{})
	c.Runner = f
	if err := c.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.Lines(); !reflect.DeepEqual(got, []string{"systemctl show --property=Version --value", "ss -ltn"}) {
		t.Fatal(got)
	}
}

func TestSiteContent(t *testing.T) {
	c, root := setup(t, "", stubRunner{})
	write(t, root, "/var/www/site.php", "x")
	wantErr(t, c, "/var/www holds site content")
}

func TestNginxHtmlContent(t *testing.T) {
	c, root := setup(t, "", stubRunner{})
	write(t, root, "/usr/share/nginx/html/app/index.php", "x")
	wantErr(t, c, "/usr/share/nginx/html holds site content")
}

func TestHiddenAndNearMissesFlagged(t *testing.T) {
	for _, f := range []string{".htaccess", "index.php", "index.htm", "404.htm", "x.PNG", "index.html.bak"} {
		c, root := setup(t, "", stubRunner{})
		write(t, root, "/var/www/html/"+f, "x")
		wantErr(t, c, "/var/www holds site content")
	}
}

func TestEmptyDirsIgnored(t *testing.T) {
	c, root := setup(t, "", stubRunner{})
	if err := os.MkdirAll(filepath.Join(root, "/var/www/empty/sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStateFile(t *testing.T) {
	c, root := setup(t, "", stubRunner{})
	write(t, root, "/etc/meow-lemp/state", "")
	wantErr(t, c, root+"/etc/meow-lemp/state exists (meow-lemp already installed)")
}

func TestEnvJSON(t *testing.T) {
	c, root := setup(t, "", stubRunner{})
	write(t, root, "/etc/lemp/env.json", "")
	wantErr(t, c, "/etc/lemp/env.json exists")
}

func TestMultipleReasonsStableOrder(t *testing.T) {
	c, root := setup(t, "nginx", stubRunner{svcName: "nginx", port: "80"})
	write(t, root, "/var/www/a.php", "x")
	write(t, root, "/usr/share/nginx/html/b.php", "x")
	write(t, root, "/etc/meow-lemp/state", "")
	write(t, root, "/etc/lemp/env.json", "{}")
	wantErr(t, c,
		"package installed: nginx",
		"service active or enabled: nginx",
		"port 80 is listening",
		"/var/www holds site content",
		"/usr/share/nginx/html holds site content",
		root+"/etc/meow-lemp/state exists (meow-lemp already installed)",
		"/etc/lemp/env.json exists",
	)
	if n := strings.Count(c.Check(context.Background()).Error(), "\n    - "); n != 7 {
		t.Fatal(n)
	}
}

func TestPkgAndPortTwoReasons(t *testing.T) {
	c, _ := setup(t, "nginx", stubRunner{port: "80"})
	wantErr(t, c, "package installed: nginx", "port 80 is listening")
}

func TestRequireInstalled(t *testing.T) {
	c, root := setup(t, "", stubRunner{})
	err := c.RequireInstalled()
	if err == nil || err.Error() != "meow has not set up this server yet. Run: meow install" {
		t.Fatal(err)
	}
	write(t, root, "/etc/meow-lemp/state", "installed=x\n")
	if err := c.RequireInstalled(); err != nil {
		t.Fatal(err)
	}
}

type cancelRunner struct {
	cancel context.CancelFunc
	after  string
}

func (r cancelRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	if c.Name == r.after {
		r.cancel()
	} else if c.Name == "systemctl" && c.Args[0] == "show" {
		return sys.Result{}, nil
	}
	return sys.Result{}, &sys.ExitError{Cmd: c, Code: 1}
}

func TestPreCancelledFailsClosed(t *testing.T) {
	c, _ := setup(t, "", stubRunner{})
	c.Runner = sys.NewFake()
	c.Svc = svc.Manager{Runner: c.Runner}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Check(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestCancelledMidwayFailsClosed(t *testing.T) {
	for _, after := range []string{"systemctl", "ss"} {
		c, _ := setup(t, "", stubRunner{})
		ctx, cancel := context.WithCancel(context.Background())
		r := cancelRunner{cancel: cancel, after: after}
		c.Runner, c.Svc = r, svc.Manager{Runner: r}
		if err := c.Check(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("%s: got %v", after, err)
		}
		cancel()
	}
}

func TestSitesRootPlainFileOrSymlink(t *testing.T) {
	c, root := setup(t, "", stubRunner{})
	if err := os.RemoveAll(filepath.Join(root, "var/www")); err != nil {
		t.Fatal(err)
	}
	write(t, root, "/var/www", "i am a file")
	if err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Both entry points follow a symlink on the web root itself.
	if err := os.Remove(filepath.Join(root, "var/www")); err != nil {
		t.Fatal(err)
	}
	write(t, root, "/srv/real/a.php", "x")
	if err := os.Symlink(filepath.Join(root, "srv/real"), filepath.Join(root, "var/www")); err != nil {
		t.Fatal(err)
	}
	wantErr(t, c, "/var/www holds site content")
}
