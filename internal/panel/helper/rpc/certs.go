package rpc

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"regexp"
	"strings"
	"time"

	"meow/internal/core/stack/site"
)

const (
	// SourceACME certificates are certbot's: issued and renewed by certbot in
	// /etc/letsencrypt (the installer's ACME client), read-only for the panel.
	SourceACME   = "acme"
	SourceCustom = "custom"
)

// Upload limits.
const (
	MaxCertPEM    = 32 << 10 // whole chain
	MaxKeyPEM     = 16 << 10
	MaxChainCerts = 8
	MinRSABits    = 2048
	MaxRSABits    = 8192
	MaxEmailLen   = 254
)

// ACME failure reasons (CodeACMEFailed message): a fixed token, never CA text.
const (
	ACMEReasonRateLimited = "rate_limited"
	ACMEReasonChallenge   = "challenge"     // HTTP-01 validation failed (DNS/port 80/firewall)
	ACMEReasonDNS         = "dns"           // CA could not resolve the name, or CAA forbids it
	ACMEReasonMissing     = "not_installed" // certbot is not on this host
	ACMEReasonOther       = "other"
)

var emailRe = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@` + site.DomainPattern + `$`)

// ValidEmail: ACME contact address (lowercase domain part).
func ValidEmail(e string) bool { return len(e) <= MaxEmailLen && emailRe.MatchString(e) }

// CheckActivation reports whether the installed certificate can serve the
// site's configured names at now. Deciding whether to request a new
// certificate is the caller's responsibility.
func (r CertGetResult) CheckActivation(now time.Time) *Error {
	switch {
	case r.Certificate == nil:
		return &Error{Code: CodeNoCert, Message: "ssl needs an installed certificate"}
	case now.Before(r.Certificate.NotBefore) || !now.Before(r.Certificate.NotAfter):
		return &Error{Code: CodeCertUnusable, Message: "The installed certificate is outside its validity period. Renew or replace it before enabling HTTPS."}
	case !r.CoversSite:
		return &Error{Code: CodeCertUnusable, Message: "The certificate must cover the site domain and its configured www alias."}
	default:
		return nil
	}
}

// UploadError says which field ("cert" or "key") is wrong; Reason is a fixed
// message that never quotes the input.
type UploadError struct {
	Field, Reason string
}

func (e *UploadError) Error() string { return e.Field + ": " + e.Reason }

// pemBlocks decodes s as nothing but PEM blocks separated by whitespace: no
// leading, trailing or in-between text.
func pemBlocks(s string) ([]*pem.Block, bool) {
	var out []*pem.Block
	rest := []byte(s)
	for {
		rest = bytes.TrimLeft(rest, " \t\r\n")
		if len(rest) == 0 {
			return out, true
		}
		if !bytes.HasPrefix(rest, []byte("-----BEGIN ")) {
			return nil, false
		}
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			return nil, false
		}
		out = append(out, b)
	}
}

// CheckUpload validates a PEM chain and key for domain at time now: only PEM,
// leaf first, chain in order, leaf currently valid and covering domain
// (SANs, single-label wildcards; CN-only certs are refused as browsers do),
// key unencrypted RSA 2048-8192 or ECDSA P-256/P-384 matching the leaf.
func CheckUpload(domain, certPEM, keyPEM string, now time.Time) ([]*x509.Certificate, crypto.Signer, *UploadError) {
	cerr := func(r string) *UploadError { return &UploadError{"cert", r} }
	kerr := func(r string) *UploadError { return &UploadError{"key", r} }
	if len(certPEM) > MaxCertPEM {
		return nil, nil, cerr("is too large")
	}
	if len(keyPEM) > MaxKeyPEM {
		return nil, nil, kerr("is too large")
	}
	blocks, ok := pemBlocks(certPEM)
	if !ok {
		return nil, nil, cerr("must contain only PEM certificates")
	}
	if len(blocks) == 0 {
		return nil, nil, cerr("must contain at least one certificate")
	}
	if len(blocks) > MaxChainCerts {
		return nil, nil, cerr("has too many certificates")
	}
	var chain []*x509.Certificate
	for _, b := range blocks {
		if b.Type != "CERTIFICATE" || len(b.Headers) > 0 {
			return nil, nil, cerr("must contain only PEM certificates")
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, nil, cerr("could not be parsed")
		}
		chain = append(chain, c)
	}
	for i := 0; i+1 < len(chain); i++ {
		if chain[i].CheckSignatureFrom(chain[i+1]) != nil {
			return nil, nil, cerr("chain is out of order or incomplete (leaf first, then its issuers)")
		}
	}
	leaf := chain[0]
	switch {
	case now.Before(leaf.NotBefore):
		return nil, nil, cerr("is not yet valid")
	case now.After(leaf.NotAfter):
		return nil, nil, cerr("has expired")
	case leaf.VerifyHostname(domain) != nil:
		return nil, nil, cerr("does not cover the site's domain")
	}

	kb, ok := pemBlocks(keyPEM)
	if !ok || len(kb) == 0 {
		return nil, nil, kerr("must be a single PEM private key")
	}
	if len(kb) == 2 && kb[0].Type == "EC PARAMETERS" { // openssl ecparam -genkey output
		kb = kb[1:]
	}
	if len(kb) != 1 {
		return nil, nil, kerr("must be a single PEM private key")
	}
	b := kb[0]
	if b.Type == "ENCRYPTED PRIVATE KEY" || strings.Contains(b.Headers["Proc-Type"], "ENCRYPTED") {
		return nil, nil, kerr("is encrypted; upload an unencrypted key")
	}
	if len(b.Headers) > 0 {
		return nil, nil, kerr("must be a single PEM private key")
	}
	var parsed any
	var err error
	switch b.Type {
	case "PRIVATE KEY":
		parsed, err = x509.ParsePKCS8PrivateKey(b.Bytes)
	case "RSA PRIVATE KEY":
		parsed, err = x509.ParsePKCS1PrivateKey(b.Bytes)
	case "EC PRIVATE KEY":
		parsed, err = x509.ParseECPrivateKey(b.Bytes)
	default:
		return nil, nil, kerr("must be a single PEM private key")
	}
	if err != nil {
		return nil, nil, kerr("could not be parsed")
	}
	var key crypto.Signer
	switch k := parsed.(type) {
	case *rsa.PrivateKey:
		if n := k.N.BitLen(); n < MinRSABits || n > MaxRSABits {
			return nil, nil, kerr("must be RSA 2048-8192 bits or ECDSA P-256/P-384")
		}
		key = k
	case *ecdsa.PrivateKey:
		if k.Curve != elliptic.P256() && k.Curve != elliptic.P384() {
			return nil, nil, kerr("must be RSA 2048-8192 bits or ECDSA P-256/P-384")
		}
		key = k
	default:
		return nil, nil, kerr("must be RSA 2048-8192 bits or ECDSA P-256/P-384")
	}
	pub, ok := leaf.PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(key.Public()) {
		return nil, nil, kerr("does not match the certificate")
	}
	return chain, key, nil
}
