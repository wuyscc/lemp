package nginx

// Real-nginx checks of Stage. They run only with MEOW_REAL_NGINX=1 and an
// nginx binary on PATH, and they WRITE fixture files under /etc/nginx (the
// real layout meow installs), so run them only in a throwaway container:
// tests/real/run.sh does that. `go test ./...` skips them.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/core/sys"
)

// realNginx skips unless the real-nginx checks were asked for, then lays out
// what meow installs next to the package's own files: conf.d/snippets with
// the PHP snippet, a certificate under lemp-certs, a per-site htpasswd and
// the site log dir.
func realNginx(t *testing.T) Layout {
	t.Helper()
	if os.Getenv("MEOW_REAL_NGINX") != "1" {
		t.Skip("set MEOW_REAL_NGINX=1 (in a throwaway container) to run against a real nginx")
	}
	if _, err := exec.LookPath("nginx"); err != nil {
		t.Skip("nginx not on PATH")
	}
	l := Layout{}
	writeReal(t, l.PHPSnippet(), "# managed by meow\nclient_max_body_size 64M;\nfastcgi_read_timeout 300s;\n")
	writeReal(t, filepath.Join(l.dir(), "lemp-htpasswd", "example.com"), "admin:$apr1$abc$def\n")
	writeReal(t, l.Htpasswd("pma"), "pma:$apr1$abc$def\n")
	certPEM, keyPEM := selfSigned(t, "example.com")
	writeReal(t, filepath.Join(l.dir(), "lemp-certs", "example.com", "fullchain.pem"), certPEM)
	writeReal(t, filepath.Join(l.dir(), "lemp-certs", "example.com", "privkey.pem"), keyPEM)
	if err := os.MkdirAll("/var/log/nginx", 0o755); err != nil {
		t.Fatal(err)
	}
	return l
}

func writeReal(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func selfSigned(t *testing.T, host string) (string, string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}))
}

// wantReject stages files and wants nginx's rejection, scrubbed of the
// staging directory and naming want.
func wantReject(t *testing.T, l Layout, files map[string]string, want ...string) {
	t.Helper()
	out, err := StageFiles(t.Context(), sys.Exec{}, l, files)
	var te *TestError
	if !errors.As(err, &te) {
		t.Fatalf("want a rejection, got err=%v out=%q", err, out)
	}
	if strings.Contains(te.Output, "meow-nginx-stage") || !strings.Contains(te.Output, "test failed") {
		t.Fatalf("output not scrubbed: %q", te.Output)
	}
	for _, w := range want {
		if !strings.Contains(te.Output, w) {
			t.Fatalf("output %q lacks %q", te.Output, w)
		}
	}
	t.Logf("nginx said: %s", te.Output)
}

func wantPass(t *testing.T, l Layout, files map[string]string) {
	t.Helper()
	out, err := StageFiles(t.Context(), sys.Exec{}, l, files)
	if err != nil {
		t.Fatalf("want a pass, got %v", err)
	}
	if !strings.Contains(out, "test is successful") || strings.Contains(out, "meow-nginx-stage") ||
		!strings.Contains(out, l.MainConf()) {
		t.Fatalf("output %q", out)
	}
}

func TestRealStage(t *testing.T) {
	l := realNginx(t)
	// One valid snippet in the live tree; the cases below stage a broken
	// candidate over it, so a pass would mean nginx read the live copy.
	writeReal(t, filepath.Join(l.Snippets(), "real.conf"), "add_header X-Real 1;\n")
	if out, err := exec.Command("nginx", "-t").CombinedOutput(); err != nil {
		t.Fatalf("live tree does not pass nginx -t: %s", out)
	}
	before := snapshotTree(t, l.dir())
	broken := "add_header X-Real 1;\nno_such_directive on;\n"
	abs := l.Snippets() + "/real.conf"

	cases := []struct {
		name  string
		files map[string]string
		want  []string // nil = must pass
	}{
		{"valid new vhost", map[string]string{"conf.d/new.conf": "server {\n    listen 80;\n    server_name new.example;\n}\n"}, nil},
		{"unknown directive", map[string]string{"conf.d/new.conf": "server {\n    listen 80;\n    foo_bar on;\n}\n"},
			[]string{`unknown directive "foo_bar" in /etc/nginx/conf.d/new.conf:3`}},
		{"missing brace", map[string]string{"conf.d/new.conf": "server {\n    listen 80;\n"},
			[]string{`unexpected end of file, expecting "}" in /etc/nginx/conf.d/new.conf`}},
		{"include of a missing file", map[string]string{"conf.d/new.conf": "server {\n    listen 80;\n    include /etc/nginx/conf.d/snippets/nope.conf;\n}\n"},
			[]string{`"/etc/nginx/conf.d/snippets/nope.conf" failed`}},
		{"broken edit of the stock default.conf", map[string]string{"conf.d/default.conf": "server {\n"},
			[]string{"/etc/nginx/conf.d/default.conf"}},
		{"absolute include reads the candidate", map[string]string{
			"conf.d/new.conf":           "server {\n    listen 80;\n    include " + abs + ";\n}\n",
			"conf.d/snippets/real.conf": broken,
		}, []string{`unknown directive "no_such_directive" in /etc/nginx/conf.d/snippets/real.conf:2`}},
		{"quoted absolute include reads the candidate", map[string]string{
			"conf.d/new.conf":           "server {\n    listen 80;\n    include \"" + abs + "\";\n}\n",
			"conf.d/snippets/real.conf": broken,
		}, []string{`/etc/nginx/conf.d/snippets/real.conf:2`}},
		{"relative include reads the candidate", map[string]string{
			"conf.d/new.conf":           "server {\n    listen 80;\n    include conf.d/snippets/real.conf;\n}\n",
			"conf.d/snippets/real.conf": broken,
		}, []string{`/etc/nginx/conf.d/snippets/real.conf:2`}},
		{"glob include reads the candidate", map[string]string{
			"conf.d/new.conf":           "server {\n    listen 80;\n    include /etc/nginx/conf.d/snippets/re*.conf;\n}\n",
			"conf.d/snippets/real.conf": broken,
		}, []string{`/etc/nginx/conf.d/snippets/real.conf:2`}},
		{"include after an opening brace on one line reads the candidate", map[string]string{
			"conf.d/new.conf":           "server {\n    listen 80;\n    location /x { include " + abs + "; }\n}\n",
			"conf.d/snippets/real.conf": broken,
		}, []string{`/etc/nginx/conf.d/snippets/real.conf:2`}},
		{"include after another directive on one line reads the candidate", map[string]string{
			"conf.d/new.conf":           "server { listen 80; include " + abs + "; }\n",
			"conf.d/snippets/real.conf": broken,
		}, []string{`/etc/nginx/conf.d/snippets/real.conf:2`}},
		{"a new snippet alone (not included) passes", map[string]string{"conf.d/snippets/other.conf": "anything at all {"}, nil},
		{"SSL vhost with the live certificate", map[string]string{"conf.d/example.com.conf": "server {\n    listen 443 ssl;\n    server_name example.com;\n" +
			"    ssl_certificate /etc/nginx/lemp-certs/example.com/fullchain.pem;\n    ssl_certificate_key /etc/nginx/lemp-certs/example.com/privkey.pem;\n}\n"}, nil},
		{"SSL vhost with a missing certificate", map[string]string{"conf.d/example.com.conf": "server {\n    listen 443 ssl;\n    server_name example.com;\n" +
			"    ssl_certificate /etc/nginx/lemp-certs/nope/fullchain.pem;\n    ssl_certificate_key /etc/nginx/lemp-certs/nope/privkey.pem;\n}\n"},
			[]string{"/etc/nginx/lemp-certs/nope/fullchain.pem"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.want == nil {
				wantPass(t, l, c.files)
			} else {
				wantReject(t, l, c.files, c.want...)
			}
		})
	}

	// The installer's golden vhosts (what `meow site add` writes) pass as
	// candidates, the phpMyAdmin one with its snippet.
	golden, _ := filepath.Glob("../../../../testdata/golden/vhost-*.conf")
	if len(golden) == 0 {
		t.Fatal("no installer golden vhosts found (run from the package directory)")
	}
	pma, err := os.ReadFile("../../../../testdata/golden/pma.conf")
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range golden {
		t.Run("installer "+filepath.Base(g), func(t *testing.T) {
			b, err := os.ReadFile(g)
			if err != nil {
				t.Fatal(err)
			}
			wantPass(t, l, map[string]string{"conf.d/example.com.conf": string(b), "conf.d/snippets/pma.conf": string(pma)})
		})
	}

	after := snapshotTree(t, l.dir())
	if len(before) != len(after) {
		t.Fatalf("live tree changed: %d -> %d entries", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("live %s changed", k)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(os.TempDir(), "meow-nginx-stage-*")); len(left) != 0 {
		t.Fatalf("staging dirs left behind: %v", left)
	}
}
