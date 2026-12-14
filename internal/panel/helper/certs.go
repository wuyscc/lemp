package helper

import (
	"context"
	"crypto"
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
	"sort"
	"strings"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/isolation"
	"meow/internal/core/stack/certbot"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/wwwalias"
	"meow/internal/panel/helper/rpc"
)

// Cert file names inside a certificate directory (certbot's live/<domain> or
// <CertDir>/<domain>); the vhost template references fullchain.pem and privkey.pem.
const (
	certChainFile  = "fullchain.pem"
	certKeyFile    = "privkey.pem"
	certSourceFile = "source"

	certbotBin = "certbot"
	// reloadHook is the installer's certbot deploy hook (modules/certbot.sh).
	reloadHook = "renewal-hooks/deploy/meow-lemp-nginx.sh"
)

// certInfo is the public metadata of a chain's leaf.
func certInfo(domain, source string, leaf *x509.Certificate) rpc.CertInfo {
	sum := sha256.Sum256(leaf.Raw)
	issuer := leaf.Issuer.CommonName
	if issuer == "" {
		issuer = leaf.Issuer.String()
	}
	names := leaf.DNSNames
	if names == nil {
		names = []string{}
	}
	return rpc.CertInfo{Domain: domain, Source: source, Names: names, Issuer: issuer, Serial: leaf.SerialNumber.Text(16),
		Fingerprint: hex.EncodeToString(sum[:]), NotBefore: leaf.NotBefore.UTC(), NotAfter: leaf.NotAfter.UTC()}
}

func (s *Server) certDir(domain string) string { return s.cfg.CertDir + "/" + domain }

// needCerts refuses cert actions when the helper has no cert dir configured.
func (s *Server) needCerts(domain string) error {
	if s.cfg.CertDir == "" {
		return errf(rpc.CodeInvalidArgs, "certificates not configured")
	}
	if err := checkDomain(domain); err != nil {
		return err
	}
	return nil
}

// hasVhost: the domain is managed only if <NginxDir>/<domain>.conf is a
// regular file. A panel can therefore not get certificates for domains it
// has no vhost for.
func (s *Server) hasVhost(domain string) error {
	r, err := os.OpenRoot(s.cfg.NginxDir)
	if err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	defer r.Close()
	fi, err := r.Lstat(domain + ".conf")
	if err != nil || !fi.Mode().IsRegular() {
		return errf(rpc.CodeNoSite, "domain has no managed vhost")
	}
	return nil
}

// ensureCertDir creates <CertDir>/<domain> (0700, helper's user). An
// existing entry must be a real directory.
func (s *Server) ensureCertDir(domain string) error {
	r, err := os.OpenRoot(s.cfg.CertDir)
	if err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	defer r.Close()
	err = r.Mkdir(domain, 0o700)
	if errors.Is(err, fs.ErrExist) {
		fi, err := r.Lstat(domain)
		if err != nil || !fi.IsDir() {
			return errf(rpc.CodePathEscape, "cert dir exists and is not a directory")
		}
		return nil
	}
	if err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	return nil
}

// parseInstalledCert decodes the leaf certificate from an installed PEM chain.
func parseInstalledCert(domain, source string, chain []byte) (rpc.CertInfo, bool, error) {
	b, _ := pem.Decode(chain)
	if b == nil {
		return rpc.CertInfo{}, false, errf(rpc.CodeIO, "installed certificate is not PEM")
	}
	leaf, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return rpc.CertInfo{}, false, errf(rpc.CodeIO, "installed certificate does not parse")
	}
	return certInfo(domain, source, leaf), true, nil
}

// readCert parses the installed chain and source of domain. ok=false if
// there is no cert dir.
func (s *Server) readCert(domain string) (rpc.CertInfo, bool, error) {
	r, err := os.OpenRoot(s.cfg.CertDir)
	if err != nil {
		return rpc.CertInfo{}, false, errf(rpc.CodeIO, err.Error())
	}
	defer r.Close()
	fi, err := r.Lstat(domain)
	if errors.Is(err, fs.ErrNotExist) {
		return rpc.CertInfo{}, false, nil
	}
	if err != nil || !fi.IsDir() {
		return rpc.CertInfo{}, false, errf(rpc.CodePathEscape, "cert dir is not a directory")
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
		return rpc.CertInfo{}, false, nil
	}
	if err != nil {
		return rpc.CertInfo{}, false, errf(rpc.CodeIO, "cannot read certificate")
	}
	src, err := read(certSourceFile)
	source := strings.TrimSpace(string(src))
	if err != nil || (source != rpc.SourceACME && source != rpc.SourceCustom) {
		source = rpc.SourceCustom // unknown origin: never auto-renewed
	}
	return parseInstalledCert(domain, source, chain)
}

// install atomically replaces the domain's cert files, then tests and
// reloads nginx; any failure restores the previous files.
func (s *Server) install(ctx context.Context, domain, source string, chain []*x509.Certificate, key crypto.Signer) (rpc.CertInfo, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return rpc.CertInfo{}, errf(rpc.CodeInternal, "cannot encode key")
	}
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	var cb strings.Builder
	for _, c := range chain {
		pem.Encode(&cb, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	if err := s.ensureCertDir(domain); err != nil {
		return rpc.CertInfo{}, err
	}
	dir := s.certDir(domain)
	steps := []txn.Step{
		s.put(dir, certKeyFile, keyPEM, 0o600, -1),
		s.put(dir, certChainFile, cb.String(), 0o644, -1),
		s.put(dir, certSourceFile, source+"\n", 0o644, -1),
	}
	if err := s.transact(ctx, steps, "nginx"); err != nil {
		return rpc.CertInfo{}, err
	}
	return certInfo(domain, source, chain[0]), nil
}

func (s *Server) certUpload(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.CertUploadArgs](raw)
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
		return nil, errf(rpc.CodeACMEExists, "a Let's Encrypt certificate exists for this domain")
	}
	chain, key, uerr := rpc.CheckUpload(a.Domain, a.Cert, a.Key, time.Now())
	if uerr != nil {
		return nil, &rpc.Error{Code: rpc.CodeCertInvalid, Field: uerr.Field, Message: uerr.Reason}
	}
	return s.install(ctx, a.Domain, rpc.SourceCustom, chain, key)
}

func (s *Server) certIssue(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.CertIssueArgs](raw)
	if err != nil {
		return nil, err
	}
	if a.Email != "" && !rpc.ValidEmail(a.Email) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid email")
	}
	return s.acmeIssue(ctx, a.Domain, a.Email, false)
}

func (s *Server) certRenew(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.DomainArgs](raw)
	if err != nil {
		return nil, err
	}
	return s.acmeIssue(ctx, a.Domain, "", true)
}

// acmeIssue has certbot issue (certonly, webroot = the vhost's doc root) or
// renew a certificate. certbot stays the only ACME client, so renewals (its
// timer, or the panel's scheduler calling `certbot renew`) never conflict.
// renew requires a certbot certificate; certbot renews only what is due.
//
// An issue covers the www alias the vhost names, unless that name does not
// exist in DNS: then the alias is dropped from the vhost first, so the
// certificate still covers every name the vhost serves, and the result says
// so with WWWSkipped.
func (s *Server) acmeIssue(ctx context.Context, domain, email string, renew bool) (any, error) {
	if err := s.needCerts(domain); err != nil {
		return nil, err
	}
	if s.cfg.LEDir == "" {
		return nil, errf(rpc.CodeInvalidArgs, "acme not configured")
	}
	if err := s.hasVhost(domain); err != nil {
		return nil, err
	}
	info, _, ok, err := s.lookupCert(domain)
	if err != nil {
		return nil, err
	}
	var args []string
	var wwwSkipped bool
	var effectiveEmail string
	if renew {
		if !ok {
			return nil, errf(rpc.CodeNotFound, "no certificate installed")
		}
		if info.Source != rpc.SourceACME {
			return nil, errf(rpc.CodeNotACME, "certificate is not managed by acme")
		}
		args = []string{"renew", "--cert-name", domain, "--non-interactive", "--config-dir", s.cfg.LEDir}
	} else {
		if ok && info.Source == rpc.SourceCustom {
			return nil, errf(rpc.CodeCustomExists, "a custom certificate exists for this domain")
		}
		webroot := sys.NewRoot(s.cfg.Root).Path(isolation.ACMERoot)
		if err := os.MkdirAll(webroot, 0o755); err != nil {
			return nil, errf(rpc.CodeIO, err.Error())
		}
		vhost, _, err := s.existing(domain)
		if err != nil {
			return nil, err
		}
		d := wwwalias.Decide(ctx, wwwalias.Facts{Phase: wwwalias.Certificate, Domain: domain,
			VhostNames: vhost.Names, Cert: ok, CertNames: info.Names, DNS: s.resolver()})
		if d.Drop {
			if err := s.dropVhostName(ctx, domain, wwwalias.Name(domain)); err != nil {
				return nil, err
			}
			wwwSkipped = d.Skipped
		}
		effectiveEmail = certbot.DefaultEmail(email, s.stateEmail())
		args = certbot.Webroot{Dir: webroot, ConfigDir: s.cfg.LEDir}.Args(certbot.Plan{
			Domain: domain,
			WWW:    d.Serve,
			Expand: d.Expand,
			Email:  effectiveEmail,
		})
	}
	if err := s.ensureReloadHook(); err != nil {
		log.Printf("helper: certbot reload hook: %v", err)
		return nil, errf(rpc.CodeCertUnusable, "Could not install the Certbot renewal hook. Check the permissions of the Certbot configuration directory.")
	}
	if err := s.certbot(ctx, args); err != nil {
		return nil, err
	}
	if !renew && s.cfg.StateFile != "" && rpc.ValidEmail(effectiveEmail) {
		_, _ = s.stateStore().SetIfUnset("acme_email", effectiveEmail)
	}
	info, _, ok, err = s.lookupCert(domain)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errf(rpc.CodeIO, "certbot did not produce a certificate")
	}
	return rpc.CertIssueResult{CertInfo: info, WWWSkipped: wwwSkipped}, nil
}

// dropVhostName removes name from the server_name of domain's vhost in a
// serving transaction (nginx -t, reload, rollback), which takes the
// configuration lock. It runs before certbot, which must not run under that
// lock (ADR 0001, rule B).
func (s *Server) dropVhostName(ctx context.Context, domain, name string) error {
	conf, err := s.readVhost(domain)
	if err != nil {
		return err
	}
	next := site.DropName(conf, name)
	if next == conf {
		return nil
	}
	step := s.put(s.cfg.NginxDir, domain+".conf", next, 0o644, -1)
	return (helperTxn{s: s}).transactServing(ctx, site.ServingChange{Nginx: []txn.Step{step}})
}

// certbot runs certbot with argv, bounded by ACMETimeout. Its output is
// never returned (it carries paths and CA text): failures map to ACMEReason* tokens.
func (s *Server) certbot(ctx context.Context, args []string) error {
	cctx, cancel := context.WithTimeout(ctx, s.cfg.ACMETimeout)
	defer cancel()
	res, err := s.cfg.Runner.Run(cctx, s.cmd(certbotBin, args...))
	switch {
	case err == nil:
		return nil
	case cctx.Err() != nil:
		return errf(rpc.CodeTimeout, "acme operation timed out")
	case errors.Is(err, exec.ErrNotFound):
		return errf(rpc.CodeACMEFailed, rpc.ACMEReasonMissing)
	}
	return errf(rpc.CodeACMEFailed, certbotReason(string(combinedOutput(res))))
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
		return rpc.ACMEReasonRateLimited
	case has("dns problem", "nxdomain", "caa record", "no valid ip addresses"):
		return rpc.ACMEReasonDNS
	case has("challenge failed", "challenges have failed", "unauthorized", "timeout during connect", "connection refused", "invalid response"):
		return rpc.ACMEReasonChallenge
	}
	return rpc.ACMEReasonOther
}

// stateEmail is the installer's acme_email (/etc/meow-lemp/state), "" if unset or invalid.
func (s *Server) stateEmail() string {
	if s.cfg.StateFile == "" {
		return ""
	}
	email := strings.TrimSpace(state.ReadKey(s.cfg.StateFile, "acme_email"))
	if !rpc.ValidEmail(email) {
		return ""
	}
	return email
}

func (s *Server) acmeEmailGet(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	return rpc.ACMEEmailInfo{Email: s.stateEmail()}, nil
}

func (s *Server) acmeEmailSet(_ context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.ACMEEmailArgs](raw)
	if err != nil {
		return nil, err
	}
	if s.cfg.StateFile == "" {
		return nil, errf(rpc.CodeInvalidArgs, "state file not configured")
	}
	email := strings.TrimSpace(a.Email)
	if email != "" && !rpc.ValidEmail(email) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid email")
	}
	if email == "" {
		err = s.stateStore().Unset("acme_email")
	} else {
		err = s.stateStore().Set("acme_email", email)
	}
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	return rpc.ACMEEmailInfo{Email: email}, nil
}

// ensureReloadHook installs the installer's certbot deploy hook (same path
// and content as `meow ssl`) unless an admin-edited one is there, so renewals
// reload nginx. A hook from before the configuration lock is replaced.
func (s *Server) ensureReloadHook() error {
	return certbot.InstallReloadHook(s.cfg.LEDir, reloadHook, hostlock.Path(s.cfg.Root, "config"), certbot.KeepEditedHook)
}

// readLive parses certbot's certificate for domain (live/<domain>/fullchain.pem,
// a symlink into archive/, both inside LEDir). ok=false if there is none.
func (s *Server) readLive(domain string) (rpc.CertInfo, bool, error) {
	if s.cfg.LEDir == "" {
		return rpc.CertInfo{}, false, nil
	}
	r, err := os.OpenRoot(s.cfg.LEDir)
	if errors.Is(err, fs.ErrNotExist) {
		return rpc.CertInfo{}, false, nil
	}
	if err != nil {
		return rpc.CertInfo{}, false, errf(rpc.CodeIO, err.Error())
	}
	defer r.Close()
	dir := "live/" + domain
	fi, err := r.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return rpc.CertInfo{}, false, nil
	}
	if err != nil || !fi.IsDir() {
		return rpc.CertInfo{}, false, errf(rpc.CodePathEscape, "certbot live entry is not a directory")
	}
	chain, err := r.ReadFile(dir + "/" + certChainFile)
	if errors.Is(err, fs.ErrNotExist) {
		return rpc.CertInfo{}, false, nil
	}
	if err != nil {
		return rpc.CertInfo{}, false, errf(rpc.CodeIO, "cannot read certificate")
	}
	return parseInstalledCert(domain, rpc.SourceACME, chain)
}

// lookupCert finds domain's certificate: certbot's, else the uploaded one.
// dir is the directory nginx must reference (fullchain.pem, privkey.pem).
func (s *Server) lookupCert(domain string) (info rpc.CertInfo, dir string, ok bool, err error) {
	if info, ok, err = s.readLive(domain); err != nil || ok {
		return info, s.cfg.LEDir + "/live/" + domain, ok, err
	}
	if s.cfg.CertDir == "" {
		return rpc.CertInfo{}, "", false, nil
	}
	info, ok, err = s.readCert(domain)
	return info, s.certDir(domain), ok, err
}

func (s *Server) certRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.DomainArgs](raw)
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
		return nil, errf(rpc.CodeCertInUse, "ssl is enabled for this domain")
	}
	if info.Source == rpc.SourceACME {
		_, err := s.run(ctx, rpc.CodeExecFailed, certbotBin, "delete", "--cert-name", a.Domain, "--non-interactive", "--config-dir", s.cfg.LEDir)
		return struct{}{}, err
	}
	var steps []txn.Step
	for _, f := range []string{certKeyFile, certChainFile, certSourceFile} {
		steps = append(steps, s.remove(dir, f))
	}
	if err := s.transact(ctx, steps, "nginx"); err != nil {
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
		if e.IsDir() && rpc.ValidDomain(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

func (s *Server) certGet(_ context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.DomainArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := checkDomain(a.Domain); err != nil {
		return nil, err
	}
	info, _, ok, err := s.lookupCert(a.Domain)
	if err != nil || !ok {
		return rpc.CertGetResult{}, err
	}
	vhost, _, err := s.existing(a.Domain)
	if err != nil {
		return nil, err
	}
	return siteCertificate(a.Domain, vhost.Names, info), nil
}

// siteCertificate is info as served by a vhost with server_name vhostNames.
func siteCertificate(domain string, vhostNames []string, info rpc.CertInfo) rpc.CertGetResult {
	return rpc.CertGetResult{Certificate: &info, CoversSite: wwwalias.CoversSite(domain, vhostNames, info.Names)}
}

func (s *Server) certList(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	out := rpc.CertListResult{Certs: []rpc.CertInfo{}}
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
