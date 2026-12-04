package helper

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Cert file names inside a certificate directory (certbot's live/<domain> or
// <CertDir>/<domain>); the vhost template references fullchain.pem and privkey.pem.
const (
	certChainFile  = "fullchain.pem"
	certKeyFile    = "privkey.pem"
	certSourceFile = "source"

	// SourceACME certificates are certbot's: issued and renewed by certbot in
	// /etc/letsencrypt (the installer's ACME client), read-only for the panel.
	SourceACME   = "acme"
	SourceCustom = "custom"

	certbotBin = "certbot"
	// reloadHook is the installer's certbot deploy hook (modules/certbot.sh).
	reloadHook = "renewal-hooks/deploy/meow-lemp-nginx.sh"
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

var (
	emailRe = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@` + domainPat + `$`)
)

// ValidEmail: ACME contact address (lowercase domain part).
func ValidEmail(e string) bool { return len(e) <= MaxEmailLen && emailRe.MatchString(e) }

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

// certInfo is the public metadata of a chain's leaf.
func certInfo(domain, source string, leaf *x509.Certificate) CertInfo {
	sum := sha256.Sum256(leaf.Raw)
	issuer := leaf.Issuer.CommonName
	if issuer == "" {
		issuer = leaf.Issuer.String()
	}
	names := leaf.DNSNames
	if names == nil {
		names = []string{}
	}
	return CertInfo{Domain: domain, Source: source, Names: names, Issuer: issuer, Serial: leaf.SerialNumber.Text(16),
		Fingerprint: hex.EncodeToString(sum[:]), NotBefore: leaf.NotBefore.UTC(), NotAfter: leaf.NotAfter.UTC()}
}

func (s *Server) certDir(domain string) string { return s.cfg.CertDir + "/" + domain }

// needCerts refuses cert actions when the helper has no cert dir configured.
func (s *Server) needCerts(domain string) error {
	if s.cfg.CertDir == "" {
		return errf(CodeInvalidArgs, "certificates not configured")
	}
	if !ValidDomain(domain) {
		return errf(CodeInvalidArgs, "invalid domain")
	}
	return nil
}

// hasVhost: the domain is managed only if <NginxDir>/<domain>.conf is a
// regular file. A panel can therefore not get certificates for domains it
// has no vhost for.
func (s *Server) hasVhost(domain string) error {
	r, err := os.OpenRoot(s.cfg.NginxDir)
	if err != nil {
		return errf(CodeIO, err.Error())
	}
	defer r.Close()
	fi, err := r.Lstat(domain + ".conf")
	if err != nil || !fi.Mode().IsRegular() {
		return errf(CodeInvalidArgs, "domain has no managed vhost")
	}
	return nil
}

// ensureCertDir creates <CertDir>/<domain> (0700, helper's user). An
// existing entry must be a real directory.
func (s *Server) ensureCertDir(domain string) error {
	r, err := os.OpenRoot(s.cfg.CertDir)
	if err != nil {
		return errf(CodeIO, err.Error())
	}
	defer r.Close()
	err = r.Mkdir(domain, 0o700)
	if errors.Is(err, fs.ErrExist) {
		fi, err := r.Lstat(domain)
		if err != nil || !fi.IsDir() {
			return errf(CodePathEscape, "cert dir exists and is not a directory")
		}
		return nil
	}
	if err != nil {
		return errf(CodeIO, err.Error())
	}
	return nil
}

// readCert parses the installed chain and source of domain. ok=false if
// there is no cert dir.
func (s *Server) readCert(domain string) (CertInfo, bool, error) {
	r, err := os.OpenRoot(s.cfg.CertDir)
	if err != nil {
		return CertInfo{}, false, errf(CodeIO, err.Error())
	}
	defer r.Close()
	fi, err := r.Lstat(domain)
	if errors.Is(err, fs.ErrNotExist) {
		return CertInfo{}, false, nil
	}
	if err != nil || !fi.IsDir() {
		return CertInfo{}, false, errf(CodePathEscape, "cert dir is not a directory")
	}
	read := func(name string) ([]byte, error) {
		fi, err := r.Lstat(domain + "/" + name)
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() {
			return nil, errors.New("not a regular file")
		}
		return r.ReadFile(domain + "/" + name)
	}
	chain, err := read(certChainFile)
	if errors.Is(err, fs.ErrNotExist) {
		return CertInfo{}, false, nil
	}
	if err != nil {
		return CertInfo{}, false, errf(CodeIO, "cannot read certificate")
	}
	src, err := read(certSourceFile)
	source := strings.TrimSpace(string(src))
	if err != nil || (source != SourceACME && source != SourceCustom) {
		source = SourceCustom // unknown origin: never auto-renewed
	}
	b, _ := pem.Decode(chain)
	if b == nil {
		return CertInfo{}, false, errf(CodeIO, "installed certificate is not PEM")
	}
	leaf, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return CertInfo{}, false, errf(CodeIO, "installed certificate does not parse")
	}
	return certInfo(domain, source, leaf), true, nil
}

// install atomically replaces the domain's cert files, then tests and
// reloads nginx; any failure restores the previous files.
func (s *Server) install(ctx context.Context, domain, source string, chain []*x509.Certificate, key crypto.Signer) (CertInfo, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return CertInfo{}, errf(CodeInternal, "cannot encode key")
	}
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	var cb strings.Builder
	for _, c := range chain {
		pem.Encode(&cb, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	if err := s.ensureCertDir(domain); err != nil {
		return CertInfo{}, err
	}
	dir := s.certDir(domain)
	steps := []step{
		func() (snapshot, error) { return s.put(dir, certKeyFile, keyPEM, 0o600, -1) },
		func() (snapshot, error) { return s.put(dir, certChainFile, cb.String(), 0o644, -1) },
		func() (snapshot, error) { return s.put(dir, certSourceFile, source+"\n", 0o644, -1) },
	}
	if err := s.transact(ctx, steps, CodeNginxTestFailed, []string{"nginx", "-t"}, "nginx"); err != nil {
		return CertInfo{}, err
	}
	return certInfo(domain, source, chain[0]), nil
}

func (s *Server) certUpload(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[CertUploadArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.needCerts(a.Domain); err != nil {
		return nil, err
	}
	if err := s.hasVhost(a.Domain); err != nil {
		return nil, err
	}
	if _, ok, err := s.readLive(a.Domain); err != nil {
		return nil, err
	} else if ok {
		return nil, errf(CodeInvalidArgs, "a Let's Encrypt certificate exists for this domain")
	}
	chain, key, uerr := CheckUpload(a.Domain, a.Cert, a.Key, time.Now())
	if uerr != nil {
		return nil, errf(CodeCertInvalid, uerr.Error())
	}
	return s.install(ctx, a.Domain, SourceCustom, chain, key)
}

func (s *Server) certIssue(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[CertIssueArgs](raw)
	if err != nil {
		return nil, err
	}
	if a.Email != "" && !ValidEmail(a.Email) {
		return nil, errf(CodeInvalidArgs, "invalid email")
	}
	return s.acmeIssue(ctx, a.Domain, a.Email, false)
}

func (s *Server) certRenew(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[DomainArgs](raw)
	if err != nil {
		return nil, err
	}
	return s.acmeIssue(ctx, a.Domain, "", true)
}

// acmeIssue has certbot issue (certonly, webroot = the vhost's doc root) or
// renew a certificate. certbot stays the only ACME client, so renewals (its
// timer, or the panel's scheduler calling `certbot renew`) never conflict.
// renew requires a certbot certificate; certbot renews only what is due.
func (s *Server) acmeIssue(ctx context.Context, domain, email string, renew bool) (any, error) {
	if err := s.needCerts(domain); err != nil {
		return nil, err
	}
	if s.cfg.LEDir == "" {
		return nil, errf(CodeInvalidArgs, "acme not configured")
	}
	if err := s.hasVhost(domain); err != nil {
		return nil, err
	}
	info, _, ok, err := s.lookupCert(domain)
	if err != nil {
		return nil, err
	}
	var args []string
	if renew {
		if !ok {
			return nil, errf(CodeNotFound, "no certificate installed")
		}
		if info.Source != SourceACME {
			return nil, errf(CodeInvalidArgs, "certificate is not managed by acme")
		}
		args = []string{"renew", "--cert-name", domain, "--non-interactive", "--config-dir", s.cfg.LEDir}
	} else {
		if ok && info.Source == SourceCustom {
			return nil, errf(CodeInvalidArgs, "a custom certificate exists for this domain")
		}
		webroot, err := s.docRootOf(domain)
		if err != nil {
			return nil, err
		}
		args = []string{"certonly", "--webroot", "-w", webroot, "--cert-name", domain, "-d", domain, "--non-interactive",
			"--agree-tos", "--keep-until-expiring", "--config-dir", s.cfg.LEDir}
		if email == "" {
			email = s.stateEmail()
		}
		if email != "" {
			args = append(args, "-m", email)
		} else {
			args = append(args, "--register-unsafely-without-email")
		}
	}
	if err := s.certbot(ctx, args); err != nil {
		return nil, err
	}
	if !renew {
		s.ensureReloadHook()
	}
	info, _, ok, err = s.lookupCert(domain)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errf(CodeIO, "certbot did not produce a certificate")
	}
	return info, nil
}

// certbot runs certbot with argv, bounded by ACMETimeout. Its output is
// never returned (it carries paths and CA text): failures map to ACMEReason* tokens.
func (s *Server) certbot(ctx context.Context, args []string) error {
	cctx, cancel := context.WithTimeout(ctx, s.cfg.ACMETimeout)
	defer cancel()
	out, err := s.cfg.Exec.Run(cctx, certbotBin, args...)
	switch {
	case err == nil:
		return nil
	case cctx.Err() != nil:
		return errf(CodeTimeout, "acme operation timed out")
	case errors.Is(err, exec.ErrNotFound):
		return errf(CodeACMEFailed, ACMEReasonMissing)
	}
	return errf(CodeACMEFailed, certbotReason(string(out)))
}

// certbotReason maps certbot's output to a fixed token.
func certbotReason(out string) string {
	out = strings.ToLower(out)
	has := func(t ...string) bool {
		for _, x := range t {
			if strings.Contains(out, x) {
				return true
			}
		}
		return false
	}
	switch {
	case has("ratelimited", "too many certificates", "too many failed", "rate limit"):
		return ACMEReasonRateLimited
	case has("dns problem", "nxdomain", "caa record", "no valid ip addresses"):
		return ACMEReasonDNS
	case has("challenge failed", "challenges have failed", "unauthorized", "timeout during connect", "connection refused", "invalid response"):
		return ACMEReasonChallenge
	}
	return ACMEReasonOther
}

// stateEmail is the installer's acme_email (/etc/meow-lemp/state), "" if unset or invalid.
func (s *Server) stateEmail() string {
	if s.cfg.StateFile == "" {
		return ""
	}
	b, err := os.ReadFile(s.cfg.StateFile)
	if err != nil {
		return ""
	}
	email := ""
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "acme_email="); ok {
			email = strings.TrimSpace(v)
		}
	}
	if !ValidEmail(email) {
		return ""
	}
	return email
}

// ensureReloadHook installs the installer's certbot deploy hook (same path
// and content as `meow ssl`) unless it exists, so renewals reload nginx.
func (s *Server) ensureReloadHook() {
	r, err := os.OpenRoot(s.cfg.LEDir)
	if err != nil {
		return
	}
	defer r.Close()
	if _, err := r.Lstat(reloadHook); err == nil {
		return
	}
	if err := r.MkdirAll(path.Dir(reloadHook), 0o755); err != nil {
		log.Printf("helper: certbot reload hook: %v", err)
		return
	}
	f, err := r.OpenFile(reloadHook, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		log.Printf("helper: certbot reload hook: %v", err)
		return
	}
	defer f.Close()
	f.WriteString("#!/bin/sh\nsystemctl reload nginx\n")
	f.Chmod(0o755)
}

// readLive parses certbot's certificate for domain (live/<domain>/fullchain.pem,
// a symlink into archive/, both inside LEDir). ok=false if there is none.
func (s *Server) readLive(domain string) (CertInfo, bool, error) {
	if s.cfg.LEDir == "" {
		return CertInfo{}, false, nil
	}
	r, err := os.OpenRoot(s.cfg.LEDir)
	if errors.Is(err, fs.ErrNotExist) {
		return CertInfo{}, false, nil
	}
	if err != nil {
		return CertInfo{}, false, errf(CodeIO, err.Error())
	}
	defer r.Close()
	dir := "live/" + domain
	fi, err := r.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return CertInfo{}, false, nil
	}
	if err != nil || !fi.IsDir() {
		return CertInfo{}, false, errf(CodePathEscape, "certbot live entry is not a directory")
	}
	chain, err := r.ReadFile(dir + "/" + certChainFile)
	if errors.Is(err, fs.ErrNotExist) {
		return CertInfo{}, false, nil
	}
	if err != nil {
		return CertInfo{}, false, errf(CodeIO, "cannot read certificate")
	}
	b, _ := pem.Decode(chain)
	if b == nil {
		return CertInfo{}, false, errf(CodeIO, "installed certificate is not PEM")
	}
	leaf, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return CertInfo{}, false, errf(CodeIO, "installed certificate does not parse")
	}
	return certInfo(domain, SourceACME, leaf), true, nil
}

// lookupCert finds domain's certificate: certbot's, else the uploaded one.
// dir is the directory nginx must reference (fullchain.pem, privkey.pem).
func (s *Server) lookupCert(domain string) (info CertInfo, dir string, ok bool, err error) {
	if info, ok, err = s.readLive(domain); err != nil || ok {
		return info, s.cfg.LEDir + "/live/" + domain, ok, err
	}
	if s.cfg.CertDir == "" {
		return CertInfo{}, "", false, nil
	}
	info, ok, err = s.readCert(domain)
	return info, s.certDir(domain), ok, err
}

func (s *Server) certRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[DomainArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.needCerts(a.Domain); err != nil {
		return nil, err
	}
	// Refuse while the vhost still points at the files (SSL on).
	conf, err := s.readVhost(a.Domain)
	if err != nil {
		return nil, err
	}
	info, dir, ok, err := s.lookupCert(a.Domain)
	if err != nil {
		return nil, err
	}
	if !ok {
		s.removeCertDir(a.Domain)
		return struct{}{}, nil
	}
	if strings.Contains(conf, dir+"/") {
		return nil, errf(CodeInvalidArgs, "ssl is enabled for this domain")
	}
	if info.Source == SourceACME {
		_, err := s.run(ctx, CodeExecFailed, certbotBin, "delete", "--cert-name", a.Domain, "--non-interactive", "--config-dir", s.cfg.LEDir)
		return struct{}{}, err
	}
	var steps []step
	for _, f := range []string{certKeyFile, certChainFile, certSourceFile} {
		steps = append(steps, func() (snapshot, error) { return s.remove(dir, f) })
	}
	if err := s.transact(ctx, steps, CodeNginxTestFailed, []string{"nginx", "-t"}, "nginx"); err != nil {
		return nil, err
	}
	s.removeCertDir(a.Domain)
	return struct{}{}, nil
}

// removeCertDir removes the domain's cert dir if it is empty.
func (s *Server) removeCertDir(domain string) {
	r, err := os.OpenRoot(s.cfg.CertDir)
	if err != nil {
		return
	}
	defer r.Close()
	if fi, err := r.Lstat(domain); err == nil && fi.IsDir() {
		r.Remove(domain) // fails (and is left) if not empty
	}
}

// readVhost returns the managed vhost of domain ("" if none).
func (s *Server) readVhost(domain string) (string, error) {
	r, err := os.OpenRoot(s.cfg.NginxDir)
	if err != nil {
		return "", errf(CodeIO, err.Error())
	}
	defer r.Close()
	fi, err := r.Lstat(domain + ".conf")
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil || !fi.Mode().IsRegular() {
		return "", errf(CodePathEscape, "managed vhost is not a regular file")
	}
	b, err := r.ReadFile(domain + ".conf")
	if err != nil {
		return "", errf(CodeIO, err.Error())
	}
	return string(b), nil
}

// certNames lists the subdirectory names of dir (inside root) that are valid domains.
func certNames(root, dir string) []string {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	defer r.Close()
	ents, err := fs.ReadDir(r.FS(), dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() && ValidDomain(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

func (s *Server) certList(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	out := CertListResult{Certs: []CertInfo{}}
	if s.cfg.CertDir == "" {
		return out, nil
	}
	seen := map[string]bool{}
	var names []string
	for _, n := range append(certNames(s.cfg.LEDir, "live"), certNames(s.cfg.CertDir, ".")...) {
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		info, _, ok, err := s.lookupCert(n)
		if err != nil {
			log.Printf("helper: cert.list domain=%s: unreadable", n)
			continue
		}
		if ok {
			out.Certs = append(out.Certs, info)
		}
	}
	return out, nil
}
