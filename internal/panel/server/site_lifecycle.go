package server

import (
	"context"
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/stack/db"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

func (s *sites) createSite(in siteReq) (*Site, error) {
	st, err := s.build(in, nil)
	if err != nil {
		return nil, err
	}
	if in.DB && st.PHPVersion == "" {
		return nil, api.FieldErr("db", "database setup requires a PHP site")
	}
	if !in.DB && (in.DBName != "" || in.DBUser != "") {
		return nil, api.FieldErr("db", "select database creation to set a name")
	}
	if err := (db.SiteOptions{Name: in.DBName, User: in.DBUser}).Validate(); err != nil {
		var field *db.SiteFieldFailure
		if errors.As(err, &field) {
			return nil, api.FieldErr(field.Field, field.Err.Error())
		}
		return nil, err
	}
	return mutateResult(&s.mu, func(ctx context.Context) (*Site, error) {
		creations := siteCreations{db: s.db}
		attempt, err := creations.reserveDirect(ctx, st.Domain, in.LetsEncrypt)
		if err != nil {
			return nil, err
		}

		if err := s.prepareSiteCreation(ctx, st, attempt.key, in); err != nil {
			return nil, err
		}
		id, err := creations.complete(ctx, attempt, st)
		if err != nil {
			return nil, siteRecordError(st.Domain, "creation", true, err)
		}
		record, err := s.get(strconv.FormatInt(id, 10))
		if err == nil {
			record.Database = st.Database
		}
		return record, err
	})
}

// prepareSiteCreation compensates for a serving failure only when this call
// successfully prepared a fresh account. A lost prepare reply or a recovered
// account leaves the keyed attempt available to the next request.
func (s *sites) prepareSiteCreation(ctx context.Context, st *Site, key string, in siteReq) error {
	var reused bool
	plan := newStepPlan(ctx, helperErr)
	plan.call("create site account "+st.Domain, func(ctx context.Context) error {
		info, err := s.h.CreateSite(ctx, rpc.SiteCreateArgs{Domain: st.Domain, User: st.User, CreationKey: key})
		if err != nil {
			return err
		}
		st.User, st.Dir, st.hostID = info.User, info.Dir, info.HostID
		reused = info.Reused
		return nil
	}, func(ctx context.Context) error {
		if reused {
			return nil
		}
		return s.h.RemoveSite(ctx, rpc.SiteRemoveArgs{Domain: st.Domain, CreationKey: key})
	})
	if in.DB {
		plan.call("create site database", func(ctx context.Context) error {
			result, err := s.h.CreateSiteDatabase(ctx, rpc.SiteDatabaseArgs{Domain: st.Domain, CreationKey: key, DBName: in.DBName, DBUser: in.DBUser})
			if err != nil {
				return err
			}
			st.Database = &result
			return nil
		}, nil)
	}
	plan.call("apply serving configuration for "+st.Domain, func(ctx context.Context) error {
		if args, ok := servingTransition(nil, st); ok {
			return s.h.ApplySiteServing(ctx, args)
		}
		if reused {
			// A prior attempt may have applied serving before losing its panel
			// record. The helper discovers and removes the existing artifacts.
			return s.h.ApplySiteServing(ctx, rpc.SiteServingArgs{Domain: st.Domain})
		}
		return nil
	}, nil)
	return plan.run()
}

func (s *sites) updateSite(id string, in siteReq) (*Site, error) {
	return mutateResult(&s.mu, func(ctx context.Context) (*Site, error) {
		prev, err := s.get(id)
		if err != nil {
			return nil, err
		}
		st, err := s.build(in, prev)
		if err != nil {
			return nil, err
		}
		if err := s.saveSiteChange(ctx, prev, st); err != nil {
			return nil, err
		}
		return s.get(id)
	})
}

// setSiteHTTPS applies the latest settings while sites.mu is held.
func (s *sites) setSiteHTTPS(ctx context.Context, current *Site, enabled bool) error {
	if current.SSL == enabled {
		return nil
	}
	next := *current
	next.SSL, next.Imported = enabled, false
	if next.Status == "active" {
		next.recordAppOrigin()
	}
	return s.saveSiteChange(ctx, current, &next)
}

// saveSiteChange reverses schedule changes if serving or the panel write
// fails. The helper commits serving changes separately, so a failed panel
// write leaves them in place for the next attempt to reconcile.
func (s *sites) saveSiteChange(ctx context.Context, prev, next *Site) error {
	if prev.purgeID != "" {
		return api.Err(fiber.StatusConflict, "purge_pending", "Finish deleting the site folder before changing its settings.")
	}
	plan := newStepPlan(ctx, helperErr)
	if err := s.planSiteScheduleChange(plan, prev, next); err != nil {
		return err
	}
	servingChanged := s.planTransition(plan, prev, next)
	plan.do("update site record", func() error {
		_, err := s.db.ExecContext(ctx, `UPDATE sites SET domain = ?, user = ?, dir = ?, status = ?, php_version = ?, root = ?, redirects = ?, auth_user = ?, auth_hash = ?,
			pm = ?, max_children = ?, ini = ?, ssl = ?, imported = ?, monitor = ?, monitor_path = ?, snippets = ?, http_port = ?, https_port = ?, app_type = ?, app_origin = ?, updated_at = ? WHERE id = ?`, append(siteValues(next), time.Now().Unix(), prev.ID)...)
		return siteRecordError(next.Domain, "update", servingChanged, err)
	}, nil)
	return plan.run()
}

func (s *sites) planSiteScheduleChange(plan *stepPlan, prev, next *Site) error {
	if prev.PHPVersion == next.PHPVersion {
		return nil
	}
	cj := &cronJobs{sites: s, h: s.h}
	entries, err := cj.load(prev)
	if err != nil || len(entries) == 0 {
		return err
	}
	es := make([]rpc.CronEntry, 0, len(entries))
	for _, entry := range entries {
		es = append(es, rpc.CronEntry{Schedule: entry.Schedule, Kind: entry.Kind, Script: entry.Script, Enabled: entry.Enabled})
	}
	write := func(ctx context.Context, st *Site) error {
		return s.h.CronWrite(ctx, rpc.CronWriteArgs{Domain: st.Domain, PHP: st.PHPVersion, Entries: es})
	}
	plan.call("update cron php "+next.Domain,
		func(ctx context.Context) error { return write(ctx, next) },
		func(ctx context.Context) error { return write(ctx, prev) })
	return nil
}

func (s *sites) deleteSite(id string, deleteFiles bool) error {
	return mutate(&s.mu, func(ctx context.Context) error {
		prev, err := s.get(id)
		if err != nil {
			return err
		}
		expectedID := prev.hostID
		hostAbsent := false
		if prev.purgeID != "" {
			if !deleteFiles {
				return api.Err(fiber.StatusConflict, "purge_pending", "File deletion is pending. Select permanently delete site folder to retry.")
			}
			expectedID = prev.purgeID
		} else if deleteFiles || expectedID == "" && prev.User != "" {
			// Resolve and pin the identity of legacy panel rows before sending
			// the removal. A lost reply must never redirect a retry to a
			// replacement site with the same domain and account name.
			if expectedID == "" {
				expectedID, err = s.h.SiteIdentity(ctx, rpc.SiteIdentityArgs{Domain: prev.Domain, User: prev.User})
				var he *rpc.Error
				if err != nil {
					if deleteFiles || !errors.As(err, &he) || he.Code != rpc.CodeNotFound {
						return helperErr(err)
					}
					hostAbsent = true
				}
			}
			if deleteFiles {
				if _, err := s.db.ExecContext(ctx, "UPDATE sites SET purge_id = ? WHERE id = ?", expectedID, prev.ID); err != nil {
					return err
				}
			} else if expectedID != "" {
				if _, err := s.db.ExecContext(ctx, "UPDATE sites SET host_id = ? WHERE id = ?", expectedID, prev.ID); err != nil {
					return err
				}
			}
		}
		if !hostAbsent {
			if err := s.h.RemoveSite(ctx, rpc.SiteRemoveArgs{
				Domain: prev.Domain, HostID: expectedID, User: prev.User,
				DeleteFiles: deleteFiles, Adopted: prev.Imported,
			}); err != nil {
				return helperErr(err)
			}
		}
		if err := (siteCreations{db: s.db}).removeSiteRecord(ctx, prev); err != nil {
			return siteRecordError(prev.Domain, "delete", true, err)
		}
		return nil
	})
}

// files reports what an active site needs: a vhost and maybe a pool. Imported sites keep
// installer-owned artifacts until their first panel save.
func files(st *Site) (vhost bool, php string) {
	if st == nil || st.Status != "active" {
		return false, ""
	}
	return true, st.PHPVersion
}

// planTransition hands the desired configuration to the helper, which owns
// validation, reload ordering and rollback of the host artifacts.
func (s *sites) planTransition(plan *stepPlan, old, next *Site) bool {
	args, ok := servingTransition(old, next)
	if ok {
		plan.call("apply serving configuration for "+args.Domain, func(ctx context.Context) error {
			return s.h.ApplySiteServing(ctx, args)
		}, nil)
	}
	return ok
}

func servingTransition(old, next *Site) (rpc.SiteServingArgs, bool) {
	wasServing, previousPHP := files(old)
	serving, php := files(next)
	if !wasServing && !serving {
		return rpc.SiteServingArgs{}, false
	}
	a := rpc.SiteServingArgs{PreviousPHP: previousPHP, Adopt: old != nil && old.Imported}
	if serving {
		a.Domain = next.Domain
		vhost := vhostArgs(next, php, false)
		if old != nil {
			vhost.PreviousAppOrigin = old.AppOrigin
		}
		vhost.CheckCertificate = next.SSL && (old == nil || !old.SSL)
		a.Vhost = &vhost
		if php != "" {
			pool := poolArgs(next, php)
			a.Pool = &pool
		}
	} else {
		a.Domain = old.Domain
	}
	return a, true
}

func siteRecordError(domain, operation string, changed bool, err error) error {
	if err == nil || !changed {
		return err
	}
	log.Printf("save panel record after site %s %s: %v", operation, domain, err)
	return api.Err(fiber.StatusInternalServerError, "site_record_pending",
		"The host change succeeded, but the panel could not save the site record. Retry the "+operation+".")
}
