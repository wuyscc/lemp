package server

import (
	"context"
	"errors"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper"
)

// ExpiringDays is the "expiring" threshold shown in the UI; RenewWindow is
// when the scheduler asks certbot to renew its certificates (certbot's own
// timer does the same; certbot renews only what is due).
const (
	ExpiringDays = 14
	RenewWindow  = 30 * 24 * time.Hour
)

func init() {
	api.Register("acme_email", helper.ValidEmail, "must be a valid email address")
}

// Cert is a certificate's public metadata plus its expiry state.
type Cert struct {
	helper.CertInfo
	DaysLeft int    `json:"days_left"` // negative once expired
	Status   string `json:"status"`    // valid | expiring | expired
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

type certs struct {
	h   Helper
	now func() time.Time
	mu  sync.Mutex // serialises mutations
}

var (
	certSort   = []string{"domain", "not_after", "source", "status"}
	certFilter = []string{"source", "status"}
)

func (s *certs) decorate(i helper.CertInfo) Cert {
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

func (s *certs) fetch(ctx context.Context) ([]helper.CertInfo, error) {
	var res helper.CertListResult
	if err := s.h.Call(ctx, helper.ActionCertList, struct{}{}, &res); err != nil {
		return nil, certErr(err)
	}
	return res.Certs, nil
}

func (s *certs) list(c fiber.Ctx) error {
	q, err := api.ParseList(c, certSort, certFilter, "not_after")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	infos, err := s.fetch(ctx)
	if err != nil {
		return err
	}
	rows := []Cert{}
	needle := strings.ToLower(q.Q)
	for _, i := range infos {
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
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	var info helper.CertInfo
	if err := s.h.Call(ctx, helper.ActionCertIssue, helper.CertIssueArgs{Domain: in.Domain, Email: in.Email}, &info); err != nil {
		return certErr(err)
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: s.decorate(info)})
}

func (s *certs) upload(c fiber.Ctx) error {
	in, err := api.Bind[uploadReq](c)
	if err != nil {
		return err
	}
	if _, _, uerr := helper.CheckUpload(in.Domain, in.Cert, in.Key, s.now()); uerr != nil {
		return uploadErr(uerr.Field, uerr.Reason)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	var info helper.CertInfo
	if err := s.h.Call(ctx, helper.ActionCertUpload, helper.CertUploadArgs{Domain: in.Domain, Cert: in.Cert, Key: in.Key}, &info); err != nil {
		return certErr(err)
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: s.decorate(info)})
}

// domainParam rejects malformed :domain values before they reach the helper.
func domainParam(c fiber.Ctx) (string, error) {
	d := c.Params("domain")
	if !helper.ValidDomain(d) {
		return "", api.Err(fiber.StatusNotFound, "not_found", "certificate not found")
	}
	return d, nil
}

func (s *certs) renew(c fiber.Ctx) error {
	d, err := domainParam(c)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	var info helper.CertInfo
	if err := s.h.Call(ctx, helper.ActionCertRenew, helper.DomainArgs{Domain: d}, &info); err != nil {
		return certErr(err)
	}
	return api.OK(c, s.decorate(info))
}

func (s *certs) remove(c fiber.Ctx) error {
	d, err := domainParam(c)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	if err := s.h.Call(ctx, helper.ActionCertRemove, helper.DomainArgs{Domain: d}, nil); err != nil {
		return certErr(err)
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
	var he *helper.Error
	if !errors.As(err, &he) {
		return helperErr(err)
	}
	switch he.Code {
	case helper.CodeCertInvalid:
		if f, r, ok := strings.Cut(he.Message, ": "); ok && (f == "cert" || f == "key") {
			return uploadErr(f, r)
		}
		return api.Err(fiber.StatusUnprocessableEntity, "cert_invalid", "the certificate was rejected")
	case helper.CodeACMEFailed:
		switch he.Message {
		case helper.ACMEReasonRateLimited:
			return api.Err(fiber.StatusTooManyRequests, "acme_failed", "the certificate authority rate limit was hit; try again later")
		case helper.ACMEReasonChallenge:
			return api.Err(fiber.StatusUnprocessableEntity, "acme_failed", "domain validation failed; check that DNS points here and port 80 is reachable")
		case helper.ACMEReasonMissing:
			return api.Err(fiber.StatusUnprocessableEntity, "certbot_missing", "certbot is not installed on this server; run 'meow ssl DOMAIN' once to install it")
		case helper.ACMEReasonDNS:
			return api.Err(fiber.StatusUnprocessableEntity, "acme_failed", "the certificate authority could not resolve the domain or a CAA record forbids issuance")
		}
		return api.Err(fiber.StatusBadGateway, "acme_failed", "the certificate authority could not issue the certificate")
	case helper.CodeBusy:
		return api.Err(fiber.StatusConflict, "busy", "another certificate operation is still running; try again shortly")
	case helper.CodeTimeout:
		return api.Err(fiber.StatusGatewayTimeout, "timeout", "the certificate operation timed out")
	case helper.CodeNotFound:
		return api.Err(fiber.StatusNotFound, "not_found", "certificate not found")
	case helper.CodeInvalidArgs:
		log.Printf("certs: helper rejected: %s", he.Message)
		switch he.Message {
		case "domain has no managed vhost":
			return api.Err(fiber.StatusUnprocessableEntity, "no_site", "the domain has no active site")
		case "ssl is enabled for this domain":
			return api.Err(fiber.StatusUnprocessableEntity, "in_use", "the certificate is in use by the site")
		case "a Let's Encrypt certificate exists for this domain":
			return api.Err(fiber.StatusUnprocessableEntity, "acme_exists", "a Let's Encrypt certificate exists for this domain; remove it before uploading one")
		case "a custom certificate exists for this domain":
			return api.Err(fiber.StatusUnprocessableEntity, "custom_exists", "a custom certificate exists for this domain; remove it before requesting Let's Encrypt")
		case "vhost has no usable document root", "document root does not exist":
			return api.Err(fiber.StatusUnprocessableEntity, "no_docroot", "the site's document root does not exist")
		case "certificate is not managed by acme":
			return api.Err(fiber.StatusUnprocessableEntity, "not_acme", "only Let's Encrypt certificates can be renewed")
		}
	}
	return helperErr(err)
}
