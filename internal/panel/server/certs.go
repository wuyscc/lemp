package server

import (
	"context"
	"log"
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

type acmeEmailReq struct {
	Email string `json:"email" validate:"omitempty,acme_email"`
}

type certs struct {
	h   *rpc.Client
	now func() time.Time
}

var (
	certSort   = []string{"domain", "not_after", "source", "status"}
	certFilter = []string{"source", "status", "domain"}
)

func decorateCert(info rpc.CertInfo, now time.Time) Cert {
	left := info.NotAfter.Sub(now)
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
	return Cert{CertInfo: info, DaysLeft: days, Status: st}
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
	now := s.now()
	for _, i := range infos {
		if _, match := domains[strings.ToLower(i.Domain)]; len(domains) > 0 && !match {
			continue
		}
		cert := decorateCert(i, now)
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
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: issuedCert{Cert: decorateCert(res.CertInfo, s.now()), WWWSkipped: res.WWWSkipped}})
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
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: decorateCert(info, s.now())})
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
	return api.OK(c, decorateCert(info, s.now()))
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

func (s *certs) getACMEEmail(c fiber.Ctx) error {
	info, err := callHelper(toolHelperTimeout, nil, s.h.ACMEEmail)
	if err != nil {
		return err
	}
	return api.OK(c, info)
}

func (s *certs) setACMEEmail(c fiber.Ctx) error {
	in, err := api.Bind[acmeEmailReq](c)
	if err != nil {
		return err
	}
	email := strings.TrimSpace(in.Email)
	info, err := callHelper(toolHelperTimeout, nil, func(ctx context.Context) (rpc.ACMEEmailInfo, error) {
		return s.h.SetACMEEmail(ctx, email)
	})
	if err != nil {
		return err
	}
	if info.Email == "" {
		auditOf(c).note("acme email cleared")
	} else {
		auditOf(c).note("acme email updated")
	}
	return api.OK(c, info)
}

// renewDue lists the installed certificates and renews every ACME one that
// expires within window. It returns the domains renewed and those that failed.
func (s *certs) renewDue(ctx context.Context, window time.Duration) (renewed, failed []string, err error) {
	res, err := s.h.CertList(ctx)
	if err != nil {
		return nil, nil, err
	}
	now := s.now()
	for _, c := range res.Certs {
		if c.Source != rpc.SourceACME || c.NotAfter.Sub(now) > window {
			continue
		}
		if ctx.Err() != nil {
			return renewed, failed, ctx.Err()
		}
		rctx, cancel := context.WithTimeout(ctx, helperTimeout)
		_, err := s.h.CertRenew(rctx, c.Domain)
		cancel()
		if err != nil {
			log.Printf("renew: %s: %v", c.Domain, err)
			failed = append(failed, c.Domain)
			continue
		}
		log.Printf("renew: %s renewed", c.Domain)
		renewed = append(renewed, c.Domain)
	}
	return renewed, failed, nil
}

// runRenewer calls renewDue at start and then every interval until ctx ends.
func (s *certs) runRenewer(ctx context.Context, interval, window time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if r, f, err := s.renewDue(ctx, window); err != nil {
			log.Printf("renew: check failed: %v", err)
		} else if len(r)+len(f) > 0 {
			log.Printf("renew: %d renewed, %d failed", len(r), len(f))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunRenewer runs the periodic ACME certificate renewer until ctx ends.
func RunRenewer(ctx context.Context, h *rpc.Client, interval, window time.Duration, now func() time.Time) {
	(&certs{h: h, now: now}).runRenewer(ctx, interval, window)
}
