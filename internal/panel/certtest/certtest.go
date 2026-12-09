// Package certtest generates throwaway certificates and keys for tests and
// provides a fake ACME client. It is imported only by tests.
package certtest

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"meow/internal/core/sys"
)

// CA is a self-signed test CA that can issue an intermediate and leaves.
type CA struct {
	Cert *x509.Certificate
	Key  crypto.Signer
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func ECKey(c elliptic.Curve) crypto.Signer { return must(ecdsa.GenerateKey(c, rand.Reader)) }
func RSAKey(bits int) crypto.Signer        { return must(rsa.GenerateKey(rand.Reader, bits)) }

var serial int64 = 1000

func sign(tmpl *x509.Certificate, parent *x509.Certificate, pub crypto.PublicKey, signer crypto.Signer) *x509.Certificate {
	serial++
	tmpl.SerialNumber = big.NewInt(serial)
	if parent == nil {
		parent = tmpl
	}
	der := must(x509.CreateCertificate(rand.Reader, tmpl, parent, pub, signer))
	return must(x509.ParseCertificate(der))
}

// NewCA returns a root CA with an intermediate signed by it; leaves are
// issued by the intermediate.
func NewCA(name string) (root, inter *CA) {
	rk := ECKey(elliptic.P256())
	now := time.Now()
	r := sign(&x509.Certificate{Subject: pkix.Name{CommonName: name + " Root"}, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}, nil, rk.Public(), rk)
	ik := ECKey(elliptic.P256())
	i := sign(&x509.Certificate{Subject: pkix.Name{CommonName: name + " Intermediate"}, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(5, 0, 0),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}, r, ik.Public(), rk)
	return &CA{r, rk}, &CA{i, ik}
}

// Leaf issues a leaf for key with the given SANs (CN = first name, or cn if set).
func (ca *CA) Leaf(key crypto.Signer, names []string, notBefore, notAfter time.Time) *x509.Certificate {
	cn := ""
	if len(names) > 0 {
		cn = names[0]
	}
	return sign(&x509.Certificate{Subject: pkix.Name{CommonName: cn}, DNSNames: names, NotBefore: notBefore, NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}, ca.Cert, key.Public(), ca.Key)
}

// CNOnly issues a leaf whose name is only in the subject CN (no SANs).
func (ca *CA) CNOnly(key crypto.Signer, cn string) *x509.Certificate {
	now := time.Now()
	return sign(&x509.Certificate{Subject: pkix.Name{CommonName: cn}, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(0, 3, 0),
		KeyUsage: x509.KeyUsageDigitalSignature}, ca.Cert, key.Public(), ca.Key)
}

// PEM encodes certificates as a chain.
func PEM(certs ...*x509.Certificate) string {
	var b strings.Builder
	for _, c := range certs {
		pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	return b.String()
}

// KeyPEM encodes key as PKCS#8 "PRIVATE KEY".
func KeyPEM(key crypto.Signer) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: must(x509.MarshalPKCS8PrivateKey(key))}))
}

// Pair issues a 90-day leaf for names from a fresh test CA and returns
// fullchain (leaf + intermediate) and key PEM.
func Pair(names ...string) (chain, key string) {
	_, inter := NewCA("Test")
	k := ECKey(elliptic.P256())
	now := time.Now()
	leaf := inter.Leaf(k, names, now.Add(-time.Hour), now.AddDate(0, 0, 90))
	return PEM(leaf, inter.Cert), KeyPEM(k)
}

// Certbot output as the real client prints it on failure.
const (
	OutRateLimited  = "An unexpected error occurred:\nurn:ietf:params:acme:error:rateLimited :: too many certificates (5) already issued"
	OutUnauthorized = "Certbot failed to authenticate some domains (authenticator: webroot).\nDomain: x\nType: unauthorized\nDetail: Invalid response from http://x/.well-known/acme-challenge/t: 404\nSome challenges have failed."
	OutNXDomain     = "Domain: x\nType: dns\nDetail: DNS problem: NXDOMAIN looking up A for x\nSome challenges have failed."
)

// FakeCertbot is a sys.Runner that answers `certbot` like the real client
// would, without any network: certonly and renew write a certificate from a
// test CA into LEDir in certbot's layout (live/<domain>/*.pem are symlinks
// into archive/<domain>/*N.pem), delete removes it. Every other command goes
// to Inner (or succeeds silently).
type FakeCertbot struct {
	mu       sync.Mutex
	CA       *CA
	LEDir    string
	Err      error         // certbot's exit error; Out is its output
	Out      string        //
	Validity time.Duration // default 90 days
	Calls    []string      // certonly: "domain email"; renew: "domain "
	Argv     [][]string    // every certbot argv
	Inner    func(name string, args []string) ([]byte, error)
	n        int
	names    map[string][]string
}

func flagVal(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func (f *FakeCertbot) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	name, args := c.Name, c.Args
	if name != "certbot" {
		if f.Inner != nil {
			out, err := f.Inner(name, args)
			return sys.Result{Stdout: out}, err
		}
		return sys.Result{}, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Argv = append(f.Argv, args)
	domain := flagVal(args, "--cert-name")
	live, arch := filepath.Join(f.LEDir, "live", domain), filepath.Join(f.LEDir, "archive", domain)
	switch args[0] {
	case "delete":
		os.RemoveAll(live)
		os.RemoveAll(arch)
		return sys.Result{}, nil
	case "certonly":
		f.Calls = append(f.Calls, domain+" "+flagVal(args, "-m"))
	case "renew":
		f.Calls = append(f.Calls, domain+" ")
	}
	if f.Err != nil {
		return sys.Result{Stdout: []byte(f.Out)}, f.Err
	}
	if f.CA == nil {
		_, f.CA = NewCA("Fake LE")
	}
	validity := f.Validity
	if validity == 0 {
		validity = 90 * 24 * time.Hour
	}
	k := ECKey(elliptic.P256())
	now := time.Now()
	names := []string{domain}
	if len(args) > 0 && args[0] == "certonly" {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-d" && args[i+1] != domain {
				names = append(names, args[i+1])
			}
		}
		if f.names == nil {
			f.names = make(map[string][]string)
		}
		f.names[domain] = names
	} else if len(f.names[domain]) > 0 {
		names = f.names[domain]
	}
	leaf := f.CA.Leaf(k, names, now.Add(-time.Minute), now.Add(validity))
	f.n++
	os.MkdirAll(live, 0o755)
	os.MkdirAll(arch, 0o755)
	for base, body := range map[string]string{"fullchain": PEM(leaf, f.CA.Cert), "privkey": KeyPEM(k)} {
		file := fmt.Sprintf("%s%d.pem", base, f.n)
		os.WriteFile(filepath.Join(arch, file), []byte(body), 0o600)
		link := filepath.Join(live, base+".pem")
		os.Remove(link)
		os.Symlink(filepath.Join("..", "..", "archive", domain, file), link)
	}
	return sys.Result{}, nil
}
