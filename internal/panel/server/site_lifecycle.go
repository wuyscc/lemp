package server

import (
	"context"
	"errors"
	"log"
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
	return (siteCreations{sites: s}).createDirect(st, in)
}

// updateSite saves in over the site; reenabled says the save turned a
// disabled site back on, which writes a new vhost.
func (s *sites) updateSite(id string, in siteReq) (st *Site, reenabled bool, err error) {
	st, err = mutateResult(&s.mu, func(ctx context.Context) (*Site, error) {
		prev, err := s.get(id)
		if err != nil {
			return nil, err
		}
		reenabled = prev.Status != "active"
		st, err := s.build(in, prev)
		if err != nil {
			return nil, err
		}
		if err := s.saveSiteChange(ctx, prev, st); err != nil {
			return nil, err
		}
		return s.get(id)
	})
	reenabled = reenabled && err == nil && st.Status == "active"
	return st, reenabled, err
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

func (st *Site) checkMutable() error {
	if st.purgeID != "" {
		return api.Err(fiber.StatusConflict, "purge_pending", "Finish deleting the site folder before changing its settings.")
	}
	return nil
}

// saveSiteChange reverses schedule changes if serving or the panel write
// fails. The helper commits serving changes separately, so a failed panel
// write leaves them in place for the next attempt to reconcile.
func (s *sites) saveSiteChange(ctx context.Context, prev, next *Site) error {
	if err := prev.checkMutable(); err != nil {
		return err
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
	plan.call("update cron php "+next.Domain,
		func(ctx context.Context) error { return cj.write(ctx, next, entries) },
		func(ctx context.Context) error { return cj.write(ctx, prev, entries) })
	return nil
}

// siteRemoval is the DELETE /sites/:id response. DatabaseWarning says why
// a requested database drop did not happen; the site is removed regardless.
type siteRemoval struct {
	DatabaseWarning string `json:"database_warning,omitempty"`
}

// deleteSite removes the site and, with deleteDatabase, then drops the
// database created with it. A failed drop is a warning, never an error: the
// objects stay on the Databases page.
func (s *sites) deleteSite(id string, deleteFiles, deleteDatabase bool) (siteRemoval, error) {
	return mutateResult(&s.mu, func(ctx context.Context) (siteRemoval, error) {
		var removal siteRemoval
		prev, err := s.get(id)
		if err != nil {
			return removal, err
		}
		expectedID := prev.hostID
		hostAbsent := false
		if prev.purgeID != "" {
			if !deleteFiles {
				return removal, api.Err(fiber.StatusConflict, "purge_pending", "File deletion is pending. Select permanently delete site folder to retry.")
			}
			expectedID = prev.purgeID
		} else if deleteFiles || expectedID == "" && (prev.User != "" || deleteDatabase) {
			// Resolve and pin the identity of legacy panel rows before sending
			// the removal. A lost reply must never redirect a retry to a
			// replacement site with the same domain and account name.
			if expectedID == "" {
				expectedID, err = s.h.SiteIdentity(ctx, rpc.SiteIdentityArgs{Domain: prev.Domain, User: prev.User})
				var he *rpc.Error
				if err != nil {
					if deleteFiles || !errors.As(err, &he) || he.Code != rpc.CodeNotFound {
						return removal, helperErr(err)
					}
					hostAbsent = true
				}
			}
			if deleteFiles {
				if _, err := s.db.ExecContext(ctx, "UPDATE sites SET purge_id = ? WHERE id = ?", expectedID, prev.ID); err != nil {
					return removal, err
				}
			} else if expectedID != "" {
				if _, err := s.db.ExecContext(ctx, "UPDATE sites SET host_id = ? WHERE id = ?", expectedID, prev.ID); err != nil {
					return removal, err
				}
			}
		}
		if hostAbsent && deleteDatabase {
			removal.DatabaseWarning = "The site was no longer on the server, so its database could not be found. Delete it from the Databases page if it is still there."
		}
		if !hostAbsent {
			if deleteDatabase && s.registry != nil {
				// sites.mu, then the registry's: the registry rows of the
				// dropped objects go before another registry change sees them.
				s.registry.mu.Lock()
				defer s.registry.mu.Unlock()
			}
			result, err := s.h.RemoveSite(ctx, rpc.SiteRemoveArgs{
				Domain: prev.Domain, HostID: expectedID, User: prev.User,
				DeleteFiles: deleteFiles, DeleteDatabase: deleteDatabase, Adopted: prev.Imported,
			})
			if err != nil {
				return removal, helperErr(err)
			}
			removal.DatabaseWarning = result.DatabaseWarning
			if result.Database != nil {
				s.forgetDroppedDatabase(ctx, *result.Database)
			}
		}
		if err := (siteCreations{sites: s}).removeSiteRecord(ctx, prev); err != nil {
			return removal, siteRecordError(prev.Domain, "delete", true, err)
		}
		return removal, nil
	})
}

// forgetDroppedDatabase removes the database registry rows of a site
// database the helper dropped; their grants cascade. The ownership ledger no
// longer holds either object, so a sync would not bring them back. A failed
// write is only logged: the rows then show objects that are gone.
func (s *sites) forgetDroppedDatabase(ctx context.Context, ref rpc.SiteDatabaseRef) {
	err := func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, "DELETE FROM databases WHERE name = ?", ref.Name); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM db_users WHERE name = ? AND host = 'localhost'", ref.User); err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err != nil {
		log.Printf("database registry: forget site database %s and user %s: %v", ref.Name, ref.User, err)
	}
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
			// Re-enabling writes a new vhost: a failed www lookup keeps www.
			vhost.WWWKeepUnknown = !wasServing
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
