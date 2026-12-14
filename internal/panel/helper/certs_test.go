package helper

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/isolation"
	"meow/internal/core/resolver"
	"meow/internal/core/stack/certbot"
	"meow/internal/core/sys"
	"meow/internal/panel/certtest"
	"meow/internal/panel/helper/rpc"
)

type certFix struct {
	*siteFix
	certs, le string
	acme      *certtest.FakeCertbot
}

// newCertFix is newSiteFix plus a cert dir, certbot's config dir and a fake
// certbot; example.com has a managed (non-SSL) vhost.
func newCertFix(t *testing.T) *certFix {
	t.Helper()
	f := &certFix{siteFix: newSiteFix(t)}
	f.certs, f.le = f.s.cfg.CertDir, filepath.Join(f.base, "letsencrypt")
	for _, d := range []string{f.certs, f.le} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.s.cfg.LEDir = f.le
	f.acme = &certtest.FakeCertbot{LEDir: f.le}
	f.fx.on = func(c call) ([]byte, error, bool) {
		if c[0] != "certbot" {
			return nil, nil, false
		}
		f.fx.calls = f.fx.calls[:len(f.fx.calls)-1] // certbot calls are asserted via f.acme.Argv
		res, err := f.acme.Run(context.Background(), sys.Cmd{Name: c[0], Args: c[1:]})
		return res.Stdout, err, true
	}
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com"}), "")
	f.fx.calls = nil
	return f
}

func (f *certFix) path(domain, name string) string { return filepath.Join(f.certs, domain, name) }

func certOf(t *testing.T, r rpc.Response) rpc.CertInfo {
	t.Helper()
	wantCode(t, r, "")
	if bytes.Contains(r.Data, []byte("PRIVATE KEY")) {
		t.Fatal("private key in response")
	}
	var c rpc.CertInfo
	if err := json.Unmarshal(r.Data, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func encKey(t *testing.T, typ string, der []byte, headers map[string]string) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: typ, Headers: headers, Bytes: der}))
}

func TestCheckUpload(t *testing.T) {
	root, inter := certtest.NewCA("Up")
	now := time.Now()
	ec := certtest.ECKey(elliptic.P256())
	ec384 := certtest.ECKey(elliptic.P384())
	rsaKey := certtest.RSAKey(2048)
	weak := certtest.RSAKey(1024)
	p224 := certtest.ECKey(elliptic.P224())
	_, edKey, _ := ed25519.GenerateKey(rand.Reader)
	other := certtest.ECKey(elliptic.P256())

	leaf := inter.Leaf(ec, []string{"example.com", "www.example.com"}, now.Add(-time.Hour), now.AddDate(0, 0, 60))
	chain := certtest.PEM(leaf, inter.Cert)
	key := certtest.KeyPEM(ec)
	ecDER, _ := x509.MarshalECPrivateKey(ec.(*ecdsa.PrivateKey))
	rsaLeaf := inter.Leaf(rsaKey, []string{"example.com"}, now.Add(-time.Hour), now.AddDate(0, 0, 60))
	wild := inter.Leaf(ec, []string{"*.example.com"}, now.Add(-time.Hour), now.AddDate(0, 0, 60))
	big := "-----BEGIN CERTIFICATE-----\n" + strings.Repeat("A", rpc.MaxCertPEM) + "\n-----END CERTIFICATE-----\n"
	weakLeaf := inter.Leaf(weak, []string{"example.com"}, now.Add(-time.Hour), now.AddDate(0, 0, 60))
	p224Leaf := inter.Leaf(p224, []string{"example.com"}, now.Add(-time.Hour), now.AddDate(0, 0, 60))
	ec384Leaf := inter.Leaf(ec384, []string{"example.com"}, now.Add(-time.Hour), now.AddDate(0, 0, 60))
	edDER, _ := x509.MarshalPKCS8PrivateKey(edKey)
	var many []*x509.Certificate
	for range rpc.MaxChainCerts + 1 {
		many = append(many, leaf)
	}

	cases := []struct {
		name, domain, cert, key string
		field                   string // "" = ok
	}{
		{"ec pkcs8", "example.com", chain, key, ""},
		{"second SAN", "www.example.com", chain, key, ""},
		{"leaf only", "example.com", certtest.PEM(leaf), key, ""},
		{"full chain with root", "example.com", certtest.PEM(leaf, inter.Cert, root.Cert), key, ""},
		{"crlf and surrounding blank lines", "example.com", "\r\n" + strings.ReplaceAll(chain, "\n", "\r\n") + "\n\n", key, ""},
		{"rsa pkcs1", "example.com", certtest.PEM(rsaLeaf), encKey(t, "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(rsaKey.(*rsa.PrivateKey)), nil), ""},
		{"ec sec1", "example.com", chain, encKey(t, "EC PRIVATE KEY", ecDER, nil), ""},
		{"ec sec1 with params", "example.com", chain, encKey(t, "EC PARAMETERS", []byte{6, 8, 42, 134, 72, 206, 61, 3, 1, 7}, nil) + encKey(t, "EC PRIVATE KEY", ecDER, nil), ""},
		{"p384", "example.com", certtest.PEM(ec384Leaf), certtest.KeyPEM(ec384), ""},
		{"wildcard covers label", "a.example.com", certtest.PEM(wild), key, ""},

		{"wildcard not apex", "example.com", certtest.PEM(wild), key, "cert"},
		{"wildcard one label only", "a.b.example.com", certtest.PEM(wild), key, "cert"},
		{"wrong domain", "example.org", chain, key, "cert"},
		{"suffix domain", "xexample.com", chain, key, "cert"},
		{"cn only", "example.com", certtest.PEM(inter.CNOnly(ec, "example.com")), key, "cert"},
		{"expired", "example.com", certtest.PEM(inter.Leaf(ec, []string{"example.com"}, now.AddDate(0, -3, 0), now.Add(-time.Minute))), key, "cert"},
		{"not yet valid", "example.com", certtest.PEM(inter.Leaf(ec, []string{"example.com"}, now.Add(time.Hour), now.AddDate(0, 3, 0))), key, "cert"},
		{"chain out of order", "example.com", certtest.PEM(inter.Cert, leaf), key, "cert"},
		{"chain wrong issuer", "example.com", certtest.PEM(leaf, root.Cert), key, "cert"},
		{"too many certs", "example.com", certtest.PEM(many...), key, "cert"},
		{"empty cert", "example.com", "", key, "cert"},
		{"garbage cert", "example.com", "hello world", key, "cert"},
		{"leading text", "example.com", "subject=CN=x\n" + chain, key, "cert"},
		{"text between certs", "example.com", certtest.PEM(leaf) + "issuer=x\n" + certtest.PEM(inter.Cert), key, "cert"},
		{"trailing data", "example.com", chain + "trailing", key, "cert"},
		{"unterminated", "example.com", strings.TrimSuffix(chain, "-----END CERTIFICATE-----\n"), key, "cert"},
		{"not a cert block", "example.com", key, key, "cert"},
		{"cert with headers", "example.com", encKey(t, "CERTIFICATE", leaf.Raw, map[string]string{"X": "y"}), key, "cert"},
		{"bad der", "example.com", encKey(t, "CERTIFICATE", []byte("nope"), nil), key, "cert"},
		{"oversize cert", "example.com", big, key, "cert"},

		{"mismatched key", "example.com", chain, certtest.KeyPEM(other), "key"},
		{"empty key", "example.com", chain, "", "key"},
		{"garbage key", "example.com", chain, "not a key", "key"},
		{"key trailing data", "example.com", chain, key + "x", "key"},
		{"key leading text", "example.com", chain, "Bag Attributes\n" + key, "key"},
		{"two keys", "example.com", chain, key + key, "key"},
		{"cert as key", "example.com", chain, chain, "key"},
		{"encrypted pkcs8", "example.com", chain, encKey(t, "ENCRYPTED PRIVATE KEY", []byte("x"), nil), "key"},
		{"encrypted legacy", "example.com", chain, encKey(t, "RSA PRIVATE KEY", []byte("x"), map[string]string{"Proc-Type": "4,ENCRYPTED", "DEK-Info": "AES-128-CBC,00"}), "key"},
		{"bad der key", "example.com", chain, encKey(t, "PRIVATE KEY", []byte("nope"), nil), "key"},
		{"weak rsa", "example.com", certtest.PEM(weakLeaf), certtest.KeyPEM(weak), "key"},
		{"p224", "example.com", certtest.PEM(p224Leaf), certtest.KeyPEM(p224), "key"},
		{"ed25519", "example.com", chain, encKey(t, "PRIVATE KEY", edDER, nil), "key"},
		{"oversize key", "example.com", chain, strings.Repeat("k", rpc.MaxKeyPEM+1), "key"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, k, err := rpc.CheckUpload(c.domain, c.cert, c.key, now)
			if c.field == "" {
				if err != nil || len(got) == 0 || k == nil {
					t.Fatalf("rejected: %v", err)
				}
				return
			}
			if err == nil || err.Field != c.field {
				t.Fatalf("want %s error, got %v", c.field, err)
			}
			if strings.Contains(err.Reason, "BEGIN") || strings.Contains(err.Reason, "example") || len(err.Reason) > 80 {
				t.Fatalf("reason echoes input: %q", err.Reason)
			}
		})
	}
}

func TestCertUploadInstalls(t *testing.T) {
	f := newCertFix(t)
	k := certtest.RSAKey(2048)
	_, inter := certtest.NewCA("Up")
	leaf := inter.Leaf(k, []string{"example.com"}, time.Now().Add(-time.Hour), time.Now().AddDate(0, 0, 30))
	keyPEM := encKey(t, "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(k.(*rsa.PrivateKey)), nil)
	c := certOf(t, do(f.s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "example.com", Cert: "\n" + certtest.PEM(leaf, inter.Cert) + "\n", Key: keyPEM}))
	if c.Domain != "example.com" || c.Source != rpc.SourceCustom || !reflect.DeepEqual(c.Names, []string{"example.com"}) ||
		c.Issuer != "Up Intermediate" || c.Serial != leaf.SerialNumber.Text(16) || len(c.Fingerprint) != 64 ||
		!c.NotAfter.Equal(leaf.NotAfter) {
		t.Fatalf("%+v", c)
	}
	if !reflect.DeepEqual(f.fx.calls, nginxOK) {
		t.Fatalf("calls %v", f.fx.calls)
	}
	// Normalised: chain re-encoded, key re-encoded as PKCS#8.
	assertFile(t, f.path("example.com", "fullchain.pem"), certtest.PEM(leaf, inter.Cert), 0o644)
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	assertFile(t, f.path("example.com", "privkey.pem"), encKey(t, "PRIVATE KEY", der, nil), 0o600)
	assertFile(t, f.path("example.com", "source"), "custom\n", 0o644)
	if fi, err := os.Lstat(filepath.Join(f.certs, "example.com")); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("cert dir %v %v", fi, err)
	}
	ents, _ := os.ReadDir(filepath.Join(f.certs, "example.com"))
	if len(ents) != 3 {
		t.Fatalf("temp files left: %v", ents)
	}
}

func TestCertUploadRefusals(t *testing.T) {
	f := newCertFix(t)
	chain, key := certtest.Pair("other.com")
	// no managed vhost for other.com
	wantCode(t, do(f.s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "other.com", Cert: chain, Key: key}), rpc.CodeNoSite)
	// invalid pair is cert_invalid with a fixed message
	r := do(f.s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "example.com", Cert: chain, Key: key})
	wantCode(t, r, rpc.CodeCertInvalid)
	if r.Error.Field != "cert" || r.Error.Message != "does not cover the site's domain" {
		t.Fatalf("field=%q msg=%q", r.Error.Field, r.Error.Message)
	}
	for _, d := range []string{"", "../etc", "example.com/../x", "EXAMPLE.com", "example.com\n", ".", "a/b.com", strings.Repeat("a", 60) + ".com"} {
		wantCode(t, do(f.s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: d, Cert: chain, Key: key}), rpc.CodeInvalidArgs)
		wantCode(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: d}), rpc.CodeInvalidArgs)
		wantCode(t, do(f.s, rpc.ActionCertRenew, rpc.DomainArgs{Domain: d}), rpc.CodeInvalidArgs)
		wantCode(t, do(f.s, rpc.ActionCertRemove, rpc.DomainArgs{Domain: d}), rpc.CodeInvalidArgs)
	}
	for _, raw := range []string{`{"domain":"example.com","cert":"x","key":"y","path":"/etc/x"}`, `{"domain":"example.com","dir":"/tmp"}`, `[]`} {
		wantCode(t, f.s.Handle(ctx5(t), rpc.Request{Action: rpc.ActionCertUpload, Args: json.RawMessage(raw)}), rpc.CodeInvalidArgs)
		wantCode(t, f.s.Handle(ctx5(t), rpc.Request{Action: rpc.ActionCertIssue, Args: json.RawMessage(raw)}), rpc.CodeInvalidArgs)
	}
	for _, e := range []string{"a b@example.com", "x@Example.com", "x@example.com\nfoo", "@example.com", "x@localhost", strings.Repeat("a", 65) + "@example.com"} {
		wantCode(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com", Email: e}), rpc.CodeInvalidArgs)
	}
	if len(f.fx.calls) != 0 || len(f.acme.Calls) != 0 {
		t.Fatalf("calls %v %v", f.fx.calls, f.acme.Calls)
	}
	if ents, _ := os.ReadDir(f.certs); len(ents) != 0 {
		t.Fatalf("cert dir written: %v", ents)
	}
}

func TestCertUploadRollsBack(t *testing.T) {
	f := newCertFix(t)
	chain1, key1 := certtest.Pair("example.com")
	certOf(t, do(f.s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "example.com", Cert: chain1, Key: key1}))
	old := readOr(f.path("example.com", "privkey.pem"), "")

	f.fx.fail["nginx -t"] = errors.New("exit status 1")
	chain2, key2 := certtest.Pair("example.com")
	wantCode(t, do(f.s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "example.com", Cert: chain2, Key: key2}), rpc.CodeNginxTestFailed)
	assertFile(t, f.path("example.com", "privkey.pem"), old, 0o600)
	assertFile(t, f.path("example.com", "fullchain.pem"), chain1, 0o644)

	// A first install that fails leaves no files behind.
	delete(f.fx.fail, "nginx -t")
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "new.example.com"}), "")
	f.fx.fail["systemctl reload -- nginx"] = errors.New("exit status 1")
	c3, k3 := certtest.Pair("new.example.com")
	wantCode(t, do(f.s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "new.example.com", Cert: c3, Key: k3}), rpc.CodeExecFailed)
	if ents, _ := os.ReadDir(filepath.Join(f.certs, "new.example.com")); len(ents) != 0 {
		t.Fatalf("files left: %v", ents)
	}
}

func TestCertDirSymlinkRefused(t *testing.T) {
	f := newCertFix(t)
	os.Symlink(f.outside, filepath.Join(f.certs, "example.com"))
	chain, key := certtest.Pair("example.com")
	wantCode(t, do(f.s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "example.com", Cert: chain, Key: key}), rpc.CodePathEscape)
	if ents, _ := os.ReadDir(f.outside); len(ents) != 0 {
		t.Fatalf("wrote through symlink: %v", ents)
	}
}

func TestCertIssueViaCertbot(t *testing.T) {
	f := newCertFix(t)
	os.WriteFile(filepath.Join(f.base, "state"), []byte("installed=2026-01-01\nacme_email=meow@example.org\n"), 0o644)
	f.s.cfg.StateFile = filepath.Join(f.base, "state")
	webroot := sys.NewRoot(f.base).Path(isolation.ACMERoot)
	c := certOf(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com", Email: "admin@example.org"}))
	if c.Source != rpc.SourceACME || c.Issuer != "Fake LE Intermediate" || !reflect.DeepEqual(f.acme.Calls, []string{"example.com admin@example.org"}) {
		t.Fatalf("%+v %v", c, f.acme.Calls)
	}
	wantArgs := []string{"certonly", "--webroot", "-w", webroot, "--cert-name", "example.com", "-d", "example.com", "--non-interactive",
		"--agree-tos", "--keep-until-expiring", "--config-dir", f.le, "-m", "admin@example.org"}
	if !reflect.DeepEqual(f.acme.Argv[0], wantArgs) {
		t.Fatalf("argv %v", f.acme.Argv[0])
	}
	// nothing of ours is written: the cert lives in certbot's dir and nginx is untouched
	if ents, _ := os.ReadDir(f.certs); len(ents) != 0 || len(f.fx.calls) != 0 {
		t.Fatalf("panel cert dir used or nginx touched: %v %v", ents, f.fx.calls)
	}
	// the installer's deploy hook is put in place for renewals
	hook := filepath.Join(f.le, "renewal-hooks", "deploy", "meow-lemp-nginx.sh")
	assertFile(t, hook, string(certbot.ReloadHook(hostlock.Path(f.s.cfg.Root, "config"))), 0o755)

	// no email given: the installer's acme_email
	certOf(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com"}))
	if f.acme.Calls[1] != "example.com meow@example.org" {
		t.Fatal(f.acme.Calls)
	}
	// neither: certbot is told explicitly
	f.s.cfg.StateFile = ""
	certOf(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com"}))
	if !slices.Contains(f.acme.Argv[2], "--register-unsafely-without-email") {
		t.Fatal(f.acme.Argv[2])
	}

	// Renew goes through `certbot renew`, which only renews what is due.
	c2 := certOf(t, do(f.s, rpc.ActionCertRenew, rpc.DomainArgs{Domain: "example.com"}))
	last := f.acme.Argv[len(f.acme.Argv)-1]
	if c2.Fingerprint == c.Fingerprint || c2.Source != rpc.SourceACME ||
		!reflect.DeepEqual(last, []string{"renew", "--cert-name", "example.com", "--non-interactive", "--config-dir", f.le}) {
		t.Fatalf("%+v %v", c2, last)
	}
}

func acmeEmailOf(t *testing.T, r rpc.Response) rpc.ACMEEmailInfo {
	t.Helper()
	wantCode(t, r, "")
	var out rpc.ACMEEmailInfo
	if err := json.Unmarshal(r.Data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestACMEEmailActionsAndAutoSave(t *testing.T) {
	f := newCertFix(t)
	f.s.cfg.StateFile = filepath.Join(f.base, "state")

	r := do(f.s, rpc.ActionACMEEmailGet, struct{}{})
	if got := acmeEmailOf(t, r); got.Email != "" {
		t.Fatalf("unset email = %q", got.Email)
	}

	wantCode(t, do(f.s, rpc.ActionACMEEmailSet, rpc.ACMEEmailArgs{Email: "bad-email"}), rpc.CodeInvalidArgs)

	// Issuing when state has no acme_email yet auto-saves it via SetIfUnset.
	certOf(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com", Email: "first@example.org"}))
	if got := acmeEmailOf(t, do(f.s, rpc.ActionACMEEmailGet, struct{}{})); got.Email != "first@example.org" {
		t.Fatalf("auto-saved email = %q, want first@example.org", got.Email)
	}

	// Issuing with another explicit email does not overwrite the saved one.
	certOf(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com", Email: "other@example.org"}))
	if got := acmeEmailOf(t, do(f.s, rpc.ActionACMEEmailGet, struct{}{})); got.Email != "first@example.org" {
		t.Fatalf("saved email overwritten = %q, want first@example.org", got.Email)
	}

	// Explicit set updates it; empty string clears it.
	if r := do(f.s, rpc.ActionACMEEmailSet, rpc.ACMEEmailArgs{Email: "updated@example.org"}); !r.OK {
		t.Fatalf("set: %+v", r.Error)
	}
	if got := acmeEmailOf(t, do(f.s, rpc.ActionACMEEmailGet, struct{}{})); got.Email != "updated@example.org" {
		t.Fatalf("updated email = %q", got.Email)
	}
	if r := do(f.s, rpc.ActionACMEEmailSet, rpc.ACMEEmailArgs{Email: ""}); !r.OK {
		t.Fatalf("clear: %+v", r.Error)
	}
	if got := acmeEmailOf(t, do(f.s, rpc.ActionACMEEmailGet, struct{}{})); got.Email != "" {
		t.Fatalf("cleared email = %q", got.Email)
	}
}

func TestCertIssueFailures(t *testing.T) {
	f := newCertFix(t)
	conf := readOr(filepath.Join(f.nginx, "example.com.conf"), "")
	failure := errors.New("exit status 1")
	for out, reason := range map[string]string{
		certtest.OutUnauthorized: rpc.ACMEReasonChallenge,
		certtest.OutRateLimited:  rpc.ACMEReasonRateLimited,
		certtest.OutNXDomain:     rpc.ACMEReasonDNS,
		"something /etc/secret":  rpc.ACMEReasonOther,
	} {
		f.acme.Err, f.acme.Out = failure, out
		r := do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com"})
		wantCode(t, r, rpc.CodeACMEFailed)
		if r.Error.Message != reason {
			t.Errorf("%q: %q", out, r.Error.Message)
		}
	}
	// certbot missing
	f.acme.Err = exec.ErrNotFound
	r := do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com"})
	wantCode(t, r, rpc.CodeACMEFailed)
	if r.Error.Message != rpc.ACMEReasonMissing {
		t.Fatal(r.Error.Message)
	}
	if ents, _ := os.ReadDir(f.certs); len(ents) != 0 || len(f.fx.calls) != 0 {
		t.Fatalf("cert written or nginx touched: %v %v", ents, f.fx.calls)
	}
	if readOr(filepath.Join(f.nginx, "example.com.conf"), "") != conf {
		t.Fatal("vhost changed")
	}

	// No vhost / bad email / no doc root: refused before certbot runs.
	f.acme.Err = nil
	n := len(f.acme.Argv)
	wantCode(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "nosite.com"}), rpc.CodeNoSite)
	wantCode(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com", Email: "no"}), rpc.CodeInvalidArgs)
	if len(f.acme.Argv) != n {
		t.Fatal(f.acme.Argv[n:])
	}
	// not configured
	f.s.cfg.LEDir = ""
	wantCode(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com"}), rpc.CodeInvalidArgs)
}

func TestCertbotTimeout(t *testing.T) {
	f := newCertFix(t)
	f.s.cfg.ACMETimeout = 20 * time.Millisecond
	f.fx.on = func(c call) ([]byte, error, bool) {
		time.Sleep(100 * time.Millisecond) // a certbot that outlives its timeout (the real executor kills it)
		return nil, context.DeadlineExceeded, true
	}
	wantCode(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com"}), rpc.CodeTimeout)
}

func TestCertRenewOnlyACME(t *testing.T) {
	f := newCertFix(t)
	wantCode(t, do(f.s, rpc.ActionCertRenew, rpc.DomainArgs{Domain: "example.com"}), rpc.CodeNotFound)
	chain, key := certtest.Pair("example.com")
	certOf(t, do(f.s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "example.com", Cert: chain, Key: key}))
	wantCode(t, do(f.s, rpc.ActionCertRenew, rpc.DomainArgs{Domain: "example.com"}), rpc.CodeNotACME)
	if len(f.acme.Argv) != 0 {
		t.Fatal(f.acme.Argv)
	}
}

// One certificate per domain: certbot's and an uploaded one exclude each other.
func TestCertOnePerDomain(t *testing.T) {
	f := newCertFix(t)
	chain, key := certtest.Pair("example.com")
	certOf(t, do(f.s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "example.com", Cert: chain, Key: key}))
	wantCode(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com"}), rpc.CodeCustomExists)
	wantCode(t, do(f.s, rpc.ActionCertRemove, rpc.DomainArgs{Domain: "example.com"}), "")

	certOf(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com"}))
	wantCode(t, do(f.s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "example.com", Cert: chain, Key: key}), rpc.CodeACMEExists)
	if _, err := os.Stat(f.path("example.com", "fullchain.pem")); err == nil {
		t.Fatal("upload written next to certbot's certificate")
	}
}

func TestVhostSSLNeedsCertAndRemoveNeedsSSLOff(t *testing.T) {
	f := newCertFix(t)
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", SSL: true}), rpc.CodeNoCert)
	certOf(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com"}))
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", SSL: true}), "")
	live := filepath.Join(f.le, "live", "example.com")
	conf := readOr(filepath.Join(f.nginx, "example.com.conf"), "")
	if !strings.Contains(conf, "ssl_certificate_key "+live+"/privkey.pem;") {
		t.Fatal(conf)
	}
	f.fx.calls = nil
	n := len(f.acme.Argv)
	wantCode(t, do(f.s, rpc.ActionCertRemove, rpc.DomainArgs{Domain: "example.com"}), rpc.CodeCertInUse)
	if _, err := os.Stat(filepath.Join(live, "privkey.pem")); err != nil || len(f.acme.Argv) != n {
		t.Fatal("removed while ssl on")
	}

	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com"}), "")
	wantCode(t, do(f.s, rpc.ActionCertRemove, rpc.DomainArgs{Domain: "example.com"}), "")
	if got := f.acme.Argv[n]; !reflect.DeepEqual(got, []string{"delete", "--cert-name", "example.com", "--non-interactive", "--config-dir", f.le}) {
		t.Fatalf("certbot %v", got)
	}
	if _, err := os.Lstat(live); err == nil {
		t.Fatal("live dir left")
	}
	// idempotent; also works once the vhost is gone (disabled/deleted site)
	wantCode(t, do(f.s, rpc.ActionCertRemove, rpc.DomainArgs{Domain: "example.com"}), "")
	wantCode(t, do(f.s, rpc.ActionCertRemove, rpc.DomainArgs{Domain: "gone.example.com"}), "")

	// uploaded certificate: the panel's dir is used and removed
	chain, key := certtest.Pair("example.com")
	certOf(t, do(f.s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "example.com", Cert: chain, Key: key}))
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", SSL: true}), "")
	if !strings.Contains(readOr(filepath.Join(f.nginx, "example.com.conf"), ""), "ssl_certificate "+f.certs+"/example.com/fullchain.pem;") {
		t.Fatal("uploaded cert not used")
	}
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com"}), "")
	f.fx.calls = nil
	wantCode(t, do(f.s, rpc.ActionCertRemove, rpc.DomainArgs{Domain: "example.com"}), "")
	if _, err := os.Lstat(filepath.Join(f.certs, "example.com")); err == nil {
		t.Fatal("cert dir left")
	}
	if !reflect.DeepEqual(f.fx.calls, nginxOK) {
		t.Fatalf("calls %v", f.fx.calls)
	}
}

func TestCertRemoveRollsBack(t *testing.T) {
	f := newCertFix(t)
	chain, key := certtest.Pair("example.com")
	certOf(t, do(f.s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "example.com", Cert: chain, Key: key}))
	f.fx.fail["nginx -t"] = errors.New("exit status 1")
	wantCode(t, do(f.s, rpc.ActionCertRemove, rpc.DomainArgs{Domain: "example.com"}), rpc.CodeNginxTestFailed)
	assertFile(t, f.path("example.com", "fullchain.pem"), chain, 0o644)
	if _, err := os.Stat(f.path("example.com", "privkey.pem")); err != nil {
		t.Fatal("key not restored")
	}
}

func TestCertList(t *testing.T) {
	f := newCertFix(t)
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "b.example.com"}), "")
	certOf(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com"}))
	chain, key := certtest.Pair("b.example.com")
	certOf(t, do(f.s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "b.example.com", Cert: chain, Key: key}))
	os.Mkdir(filepath.Join(f.certs, "empty.example.com"), 0o700)
	os.Mkdir(filepath.Join(f.certs, "Not_A_Domain"), 0o700)
	os.WriteFile(filepath.Join(f.certs, "file.com"), []byte("x"), 0o600)
	os.MkdirAll(filepath.Join(f.certs, "broken.com"), 0o700)
	os.WriteFile(filepath.Join(f.certs, "broken.com", "fullchain.pem"), []byte("garbage"), 0o600)
	// certbot extras: its README, a lineage without files, a certificate made by `meow ssl` (no panel involvement)
	os.WriteFile(filepath.Join(f.le, "live", "README"), []byte("x"), 0o644)
	os.Mkdir(filepath.Join(f.le, "live", "nofiles.example.com"), 0o755)
	f.acme.Run(context.Background(), sys.Cmd{Name: "certbot", Args: []string{"certonly", "--cert-name", "meow.example.com"}})

	r := do(f.s, rpc.ActionCertList, nil)
	wantCode(t, r, "")
	if bytes.Contains(r.Data, []byte("PRIVATE")) {
		t.Fatal("key listed")
	}
	var res rpc.CertListResult
	json.Unmarshal(r.Data, &res)
	var got []string
	for _, c := range res.Certs {
		got = append(got, c.Domain+" "+c.Source)
	}
	if want := []string{"b.example.com custom", "example.com acme", "meow.example.com acme"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	wantCode(t, f.s.Handle(ctx5(t), rpc.Request{Action: rpc.ActionCertList, Args: json.RawMessage(`{"dir":"/etc"}`)}), rpc.CodeInvalidArgs)
}

// Over the real socket: the log has action, domain and result, never the key.
func TestCertUploadNotLogged(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	f := newCertFix(t)
	c := &rpc.Client{Socket: startServer(t, f.s)}
	chain, key := certtest.Pair("example.com")
	var info rpc.CertInfo
	if err := c.Call(ctx5(t), rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "example.com", Cert: chain, Key: key}, &info); err != nil {
		t.Fatal(err)
	}
	_, other := certtest.Pair("example.com")
	err := c.Call(ctx5(t), rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: "example.com", Cert: chain, Key: other}, nil)
	var he *rpc.Error
	if !errors.As(err, &he) || he.Code != rpc.CodeCertInvalid || strings.Contains(he.Message, "PRIVATE") {
		t.Fatalf("%v", err)
	}
	l := logs.String()
	if !strings.Contains(l, `action="cert.upload" domain=example.com result=ok`) ||
		!strings.Contains(l, `action="cert.upload" domain=example.com result=cert_invalid`) {
		t.Fatalf("log: %s", l)
	}
	keyBody := strings.Split(key, "\n")[1]
	if strings.Contains(l, "PRIVATE") || strings.Contains(l, keyBody) || strings.Contains(l, "CERTIFICATE") {
		t.Fatalf("pem logged: %s", l)
	}
}

func TestCertIssueReplacesOnlyTheLegacyReloadHook(t *testing.T) {
	f := newCertFix(t)
	hook := filepath.Join(f.le, "renewal-hooks", "deploy", "meow-lemp-nginx.sh")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte(certbot.LegacyReloadHook), 0o755); err != nil {
		t.Fatal(err)
	}
	certOf(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com", Email: "admin@example.org"}))
	assertFile(t, hook, string(certbot.ReloadHook(hostlock.Path(f.s.cfg.Root, "config"))), 0o755)

	custom := "#!/bin/sh\nsystemctl reload nginx && logger renewed\n"
	if err := os.WriteFile(hook, []byte(custom), 0o755); err != nil {
		t.Fatal(err)
	}
	certOf(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com", Email: "admin@example.org"}))
	assertFile(t, hook, custom, 0o755)
}

func TestTurningWWWOnNeedsACertificateThatCoversIt(t *testing.T) {
	f := newCertFix(t)
	certOf(t, do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com"}))
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", SSL: true}), "")
	conf := filepath.Join(f.nginx, "example.com.conf")
	before := readOr(conf, "")

	r := do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", SSL: true, WWW: new(true)})
	wantCode(t, r, rpc.CodeCertUnusable)
	if !strings.Contains(r.Error.Message, "www.example.com") || !strings.Contains(r.Error.Message, "new certificate") {
		t.Fatalf("message %q", r.Error.Message)
	}
	if readOr(conf, "") != before {
		t.Fatal("vhost changed")
	}
	// Over HTTP the alias needs no certificate.
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", WWW: new(true)}), "")
	if !strings.Contains(readOr(conf, ""), "server_name example.com www.example.com;") {
		t.Fatal(readOr(conf, ""))
	}
}

func TestCertIssueDropsAWWWAliasWithoutDNS(t *testing.T) {
	for _, tc := range []struct {
		name   string
		lookup func(context.Context, string) ([]string, error)
		skip   bool
	}{
		{"resolves", resolver.AllResolve().LookupHost, false},
		{"no record", resolver.Static("example.com").LookupHost, true},
		{"lookup failed", func(context.Context, string) ([]string, error) { return nil, errors.New("no resolver") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCertFix(t)
			wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", WWW: new(true)}), "")
			f.s.cfg.LookupHost = tc.lookup
			f.fx.calls = nil
			r := do(f.s, rpc.ActionCertIssue, rpc.CertIssueArgs{Domain: "example.com", Email: "a@example.com"})
			wantCode(t, r, "")
			var res rpc.CertIssueResult
			if err := json.Unmarshal(r.Data, &res); err != nil {
				t.Fatal(err)
			}
			argv := strings.Join(f.acme.Argv[0], " ")
			conf := readOr(filepath.Join(f.nginx, "example.com.conf"), "")
			if res.WWWSkipped != tc.skip || strings.Contains(argv, "-d www.example.com") == tc.skip ||
				strings.Contains(conf, "www.example.com") == tc.skip {
				t.Fatalf("www_skipped=%v argv=%s\n%s", res.WWWSkipped, argv, conf)
			}
			if !tc.skip {
				if len(f.fx.calls) != 0 {
					t.Fatalf("nginx touched: %v", f.fx.calls)
				}
				return
			}
			// The vhost was changed in a serving transaction, and the
			// certificate covers every name it still serves.
			if !reflect.DeepEqual(f.fx.calls, nginxOK) {
				t.Fatalf("calls %v", f.fx.calls)
			}
			if !strings.Contains(conf, "server_name example.com;") {
				t.Fatal(conf)
			}
			wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", SSL: true, CheckCertificate: true}), "")
		})
	}
}
