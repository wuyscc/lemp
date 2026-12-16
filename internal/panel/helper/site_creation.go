package helper

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"meow/internal/core/hostunit"
	"meow/internal/core/isolation"
	"meow/internal/panel/helper/rpc"
)

// sitePrepareCreation runs with the site's lifecycle lock. A recovered
// account may already have a live site, so only a fresh host preparation can
// be compensated by this call.
func (s *Server) sitePrepareCreation(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.SitePrepareCreationArgs](raw)
	if err != nil {
		return nil, err
	}
	if !isolation.ValidCreationKey(a.CreationKey) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid site creation key")
	}
	if a.Serving != nil && (a.Serving.Domain != a.Domain || a.Serving.Vhost == nil || a.Serving.Adopt) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid serving configuration for the creation")
	}
	info, err := s.prepareSiteAccount(ctx, a.SiteCreateArgs)
	if err != nil {
		return nil, err
	}
	out := rpc.SitePrepareCreationResult{SiteInfo: info}
	if a.Database != nil {
		database, err := s.provisionSiteDatabase(ctx, rpc.SiteDatabaseArgs{
			Domain: a.Domain, CreationKey: a.CreationKey, DBName: a.Database.Name, DBUser: a.Database.User,
		})
		if err != nil {
			if definitePreparationFailure(err, false) {
				err = s.compensateSiteCreation(ctx, a, out, err)
			}
			return nil, err
		}
		out.Database = &database
	}
	if a.Serving == nil && !info.Reused {
		return out, nil
	}
	// A disabled retry may need to remove serving from the previous call.
	serving := rpc.SiteServingArgs{Domain: a.Domain}
	if a.Serving != nil {
		serving = *a.Serving
	}
	if err := s.applyServing(ctx, serving); err != nil {
		if definitePreparationFailure(err, true) {
			err = s.compensateSiteCreation(ctx, a, out, err)
		}
		return nil, err
	}
	return out, nil
}

func definitePreparationFailure(err error, serving bool) bool {
	he, ok := errors.AsType[*rpc.Error](err)
	if !ok {
		// The serving transaction returns some local errors directly.
		return serving && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
	}
	switch he.Code {
	case rpc.CodeInvalidArgs, rpc.CodeDBExists, rpc.CodeNginxTestFailed, rpc.CodePHPTestFailed,
		rpc.CodeVhostUserEdited, rpc.CodeConflict, rpc.CodeNoCert, rpc.CodePathEscape:
		return true
	case rpc.CodeExecFailed, rpc.CodeInternal, rpc.CodeIO:
		return serving
	default:
		return false
	}
}

func (s *Server) compensateSiteCreation(ctx context.Context, a rpc.SitePrepareCreationArgs, prepared rpc.SitePrepareCreationResult, cause error) error {
	if prepared.Reused || ctx.Err() != nil {
		return cause
	}
	// Retiring the site verifies serving cleanup before dropping its database.
	// Keep the lifecycle lock through the retirement and any ownership check.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	remove := rpc.SiteRemoveArgs{Domain: a.Domain, CreationKey: a.CreationKey}
	if prepared.Database != nil {
		remove.HostID, remove.DeleteDatabase = prepared.HostID, true
	}
	retired, err := s.retireSite(cleanup, remove)
	if err == nil && retired.DatabaseWarning != "" {
		err = errors.New(retired.DatabaseWarning)
	}
	if err == nil {
		return cause
	}
	log.Printf("helper: site.prepare_creation %s: cleanup incomplete: %s", a.Domain, hostunit.CompactDiagnostic(err.Error()))
	if failure, ok := errors.AsType[*rpc.Error](cause); ok {
		out := *failure
		out.CleanupIncomplete = true
		return &out
	}
	return &rpc.Error{Code: rpc.CodeInternal, Message: cause.Error(), CleanupIncomplete: true}
}
