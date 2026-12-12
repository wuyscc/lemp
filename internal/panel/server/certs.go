package server

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

// ExpiringDays is the "expiring" threshold shown in the UI; RenewWindow is
// when the scheduler asks certbot to renew its certificates (certbot's own
// timer does the same; certbot renews only what is due).
const (
	ExpiringDays = 14
	RenewWindow  = 30 * 24 * time.Hour
)

// Cert is a certificate's public metadata plus its expiry state.
type Cert struct {
	rpc.CertInfo
	DaysLeft int    `json:"days_left"` // negative once expired
	Status   string `json:"status"`    // valid | expiring | expired
}

// issuedCert is a newly issued certificate. WWWSkipped: www.<domain> had no
// DNS record, so the certificate leaves it out and the site no longer serves it.
type issuedCert struct {
	Cert
	WWWSkipped bool `json:"www_skipped"`
}

type issueReq struct {
	Domain string `json:"domain" validate:"required,domain"`
	Email  string `json:"email" validate:"required,acme_email"`
}

type uploadReq struct {
	Domain string `json:"domain" validate:"required,domain"`
	Cert   string `json:"cert" validate:"required,max=32768"`
	Key    string `json:"key" validate:"required,max=16384"`
}

// CertStore is the subset of *rpc.Client used for certificate operations.
type CertStore interface {
	CertList(ctx context.Context) (rpc.CertListResult, error)
	CertIssue(ctx context.Context, args rpc.CertIssueArgs) (rpc.CertIssueResult, error)
	CertUpload(ctx context.Context, args rpc.CertUploadArgs) (rpc.CertInfo, error)
	CertRenew(ctx context.Context, domain string) (rpc.CertInfo, error)
	CertRemove(ctx context.Context, domain string) error
}

type certs struct {
	h   CertStore
	now func() time.Time
}

var (
	certSort   = []string{"domain", "not_after", "source", "status"}
	certFilter = []string{"source", "status", "domain"}
)

func (s *certs) decorate(i rpc.CertInfo) Cert {
	left := i.NotAfter.Sub(s.now())
	days := int(left.Hours() / 24)
	if left < 0 {
		days = -int((-left + 24*time.Hour - 1).Hours() / 24)
	}
	st := "valid"
	switch {
	case left <= 0:
		st = "expired"
	case days < ExpiringDays:
		st = "expiring"
	}
	return Cert{CertInfo: i, DaysLeft: days, Status: st}
}

func (s *certs) list(c fiber.Ctx) error {
	q, err := api.ParseList(c, certSort, certFilter, "not_after")
	if err != nil {
		return err
	}
	domains := map[string]struct{}{}
	if filter, ok := q.Filter["domain"]; ok {
		for _, value := range strings.Split(filter, ",") {
			domain := strings.ToLower(strings.TrimSpace(value))
			if !rpc.ValidDomain(domain) {
				return api.Err(fiber.StatusUnprocessableEntity, "invalid_query", "filter[domain] must be a comma-separated list of domains")
			}
			domains[domain] = struct{}{}
		}
	}
	res, err := callHelper(helperTimeout, certErr, s.h.CertList)
	if err != nil {
		return err
	}
	infos := res.Certs
	rows := []Cert{}
	needle := strings.ToLower(q.Q)
	for _, i := range infos {
		if _, match := domains[strings.ToLower(i.Domain)]; len(domains) > 0 && !match {
			continue
		}
		cert := s.decorate(i)
		if needle != "" && !strings.Contains(i.Domain, needle) {
			continue
		}
		if v, ok := q.Filter["source"]; ok && cert.Source != v {
			continue
		}
		if v, ok := q.Filter["status"]; ok && cert.Status != v {
			continue
		}
		rows = append(rows, cert)
	}
	rank := map[string]int{"expired": 0, "expiring": 1, "valid": 2}
	less := func(a, b Cert) int {
		switch q.Sort.Field {
		case "domain":
			return strings.Compare(a.Domain, b.Domain)
		case "source":
			return strings.Compare(a.Source, b.Source)
		case "status":
			return rank[a.Status] - rank[b.Status]
		}
		return a.NotAfter.Compare(b.NotAfter)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		d := less(rows[i], rows[j])
		if d == 0 {
			return rows[i].Domain < rows[j].Domain
		}
		if q.Sort.Desc {
			return d > 0
		}
		return d < 0
	})
	total := len(rows)
	lo := min(q.Offset(), total)
	hi := min(lo+q.PerPage, total)
	return api.List(c, rows[lo:hi], q, total)
}

func (s *certs) issue(c fiber.Ctx) error {
	in, err := api.Bind[issueReq](c)
	if err != nil {
		return err
	}
	res, err := callHelper(helperTimeout, certErr, func(ctx context.Context) (rpc.CertIssueResult, error) {
		return s.h.CertIssue(ctx, rpc.CertIssueArgs{Domain: in.Domain, Email: in.Email})
	})
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: issuedCert{Cert: s.decorate(res.CertInfo), WWWSkipped: res.WWWSkipped}})
}

func (s *certs) upload(c fiber.Ctx) error {
	in, err := api.Bind[uploadReq](c)
	if err != nil {
		return err
	}
	info, err := callHelper(helperTimeout, certErr, func(ctx context.Context) (rpc.CertInfo, error) {
		return s.h.CertUpload(ctx, rpc.CertUploadArgs{Domain: in.Domain, Cert: in.Cert, Key: in.Key})
	})
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: s.decorate(info)})
}

// domainParam rejects malformed :domain values before they reach the rpc.
func domainParam(c fiber.Ctx) (string, error) {
	d := c.Params("domain")
	if !rpc.ValidDomain(d) {
		return "", api.Err(fiber.StatusNotFound, "not_found", "certificate not found")
	}
	return d, nil
}

func (s *certs) renew(c fiber.Ctx) error {
	d, err := domainParam(c)
	if err != nil {
		return err
	}
	info, err := callHelper(helperTimeout, certErr, func(ctx context.Context) (rpc.CertInfo, error) {
		return s.h.CertRenew(ctx, d)
	})
	if err != nil {
		return err
	}
	return api.OK(c, s.decorate(info))
}

func (s *certs) remove(c fiber.Ctx) error {
	d, err := domainParam(c)
	if err != nil {
		return err
	}
	if err := callHelperVoid(helperTimeout, certErr, func(ctx context.Context) error {
		return s.h.CertRemove(ctx, d)
	}); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}

func uploadErr(field, reason string) error {
	return &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed",
		Fields: []api.FieldError{{Field: field, Message: reason}}}
}

// certErr maps helper failures to fixed API errors. Helper messages that are
// fixed tokens (cert/key reasons, ACME reasons) are mapped; everything else
// is logged and replaced by a generic message.
func certErr(err error) error {
	var he *rpc.Error
	if !errors.As(err, &he) {
		return helperErr(err)
	}
	switch he.Code {
	case rpc.CodeCertInvalid:
		if he.Field == "cert" || he.Field == "key" {
			return uploadErr(he.Field, he.Message)
		}
		return api.Err(fiber.StatusUnprocessableEntity, "cert_invalid", "the certificate was rejected")
	case rpc.CodeACMEFailed:
		switch he.Message {
		case rpc.ACMEReasonRateLimited:
			return api.Err(fiber.StatusTooManyRequests, "acme_failed", "the certificate authority rate limit was hit; try again later")
		case rpc.ACMEReasonChallenge:
			return api.Err(fiber.StatusUnprocessableEntity, "acme_failed", "domain validation failed; check DNS for the domain and any www alias, and make sure port 80 is reachable")
		case rpc.ACMEReasonMissing:
			return api.Err(fiber.StatusUnprocessableEntity, "certbot_missing", "Certbot is missing. Install the certbot package on the server, then retry.")
		case rpc.ACMEReasonDNS:
			return api.Err(fiber.StatusUnprocessableEntity, "acme_failed", "the certificate authority could not resolve the domain or a CAA record forbids issuance")
		}
		return api.Err(fiber.StatusBadGateway, "acme_failed", "the certificate authority could not issue the certificate")
	case rpc.CodeBusy:
		return busyErr(he, "another certificate operation is still running; try again shortly")
	case rpc.CodeTimeout:
		return api.Err(fiber.StatusGatewayTimeout, "timeout", "the certificate operation timed out")
	case rpc.CodeNotFound:
		return api.Err(fiber.StatusNotFound, "not_found", "certificate not found")
	case rpc.CodeNoSite:
		return api.Err(fiber.StatusUnprocessableEntity, "no_site", "the domain has no active site")
	case rpc.CodeCertInUse:
		return api.Err(fiber.StatusUnprocessableEntity, "in_use", "the certificate is in use by the site")
	case rpc.CodeACMEExists:
		return api.Err(fiber.StatusUnprocessableEntity, "acme_exists", "a Let's Encrypt certificate exists for this domain; remove it before uploading one")
	case rpc.CodeCustomExists:
		return api.Err(fiber.StatusUnprocessableEntity, "custom_exists", "a custom certificate exists for this domain; remove it before requesting Let's Encrypt")
	case rpc.CodeNoDocRoot:
		return api.Err(fiber.StatusUnprocessableEntity, "no_docroot", "the site's document root does not exist")
	case rpc.CodeNotACME:
		return api.Err(fiber.StatusUnprocessableEntity, "not_acme", "only Let's Encrypt certificates can be renewed")
	}
	return helperErr(err)
}
