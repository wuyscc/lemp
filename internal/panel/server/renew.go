package server

import (
	"context"
	"log"
	"time"

	"meow/internal/panel/helper"
)

// RenewDue lists the installed certificates and renews every ACME one that
// expires within window. It returns the domains renewed and those that failed.
func RenewDue(ctx context.Context, h Helper, now time.Time, window time.Duration) (renewed, failed []string, err error) {
	var res helper.CertListResult
	if err := h.Call(ctx, helper.ActionCertList, struct{}{}, &res); err != nil {
		return nil, nil, err
	}
	for _, c := range res.Certs {
		if c.Source != helper.SourceACME || c.NotAfter.Sub(now) > window {
			continue
		}
		if ctx.Err() != nil {
			return renewed, failed, ctx.Err()
		}
		rctx, cancel := context.WithTimeout(ctx, helperTimeout)
		err := h.Call(rctx, helper.ActionCertRenew, helper.DomainArgs{Domain: c.Domain}, nil)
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

// RunRenewer calls RenewDue at start and then every interval until ctx ends.
func RunRenewer(ctx context.Context, h Helper, interval, window time.Duration, now func() time.Time) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if r, f, err := RenewDue(ctx, h, now(), window); err != nil {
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
