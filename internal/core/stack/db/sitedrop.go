package db

import (
	"cmp"
	"context"
	"errors"
)

// DropSite drops the database and account that Provision made for a site's
// creation (see ReadSiteCredentials), then forgets their saved credentials.
// ok is false when that creation has no completed database; nothing changes
// then. Both objects must be in the ownership ledger when cleanup starts.
// A checkpoint lets a retry finish the remaining owned objects safely.
// Privileges that other managed accounts hold on the database are revoked
// first, so they do not carry over to a later database of the same name.
//
// It holds the site credentials lock (re-entered when ctx has it), waiting
// CredsWait. The returned Provisioned never carries the password. In dry-run
// it only previews the drop.
func (s Server) DropSite(ctx context.Context, domain, creation string) (Provisioned, bool, error) {
	if s.Creds == nil {
		return Provisioned{}, false, errors.New("dropping a site database needs a credentials store")
	}
	if !s.dry() {
		lockCtx, unlock, err := LockSiteCredentialsWithin(ctx, s.Creds.Path, cmp.Or(s.CredsWait, siteCredentialsWait))
		if err != nil {
			return Provisioned{}, false, err
		}
		defer unlock()
		ctx = lockCtx
	}
	key := SiteCredentialKey(domain, creation)
	record, ok, err := readSiteDBRecord(s.Creds, key)
	if err != nil || !ok {
		return Provisioned{}, false, err
	}
	p := Provisioned{Name: record.Name, User: record.User}
	dropDB, dropUser := true, true
	switch record.Phase {
	case "":
		if err := s.owns(p.Name, p.User, "localhost"); err != nil {
			return p, true, err
		}
	case droppingSiteDB:
		state, err := s.inspectSiteDB(ctx, &record)
		if err != nil {
			return p, true, err
		}
		if (state.schema && !state.schemaRecorded) || (state.user && !state.userRecorded) {
			return p, true, ErrNotManaged
		}
		dropDB, dropUser = state.schemaRecorded, state.userRecorded
	default:
		return p, true, errors.New("invalid site database cleanup record")
	}
	if s.dry() {
		s.UI.DrySkip("drop database " + p.Name + " and user " + Account(p.User, "localhost"))
		return p, true, nil
	}
	if record.Phase == "" {
		if err := s.checkpointSiteDB(key, &record, droppingSiteDB); err != nil {
			return p, true, err
		}
	}
	if dropDB {
		if err := s.revokeOthers(ctx, p.Name, p.User); err != nil {
			return p, true, err
		}
		if err := s.DropDB(ctx, p.Name); err != nil {
			return p, true, err
		}
	}
	if dropUser {
		if err := s.DropUser(ctx, p.User, "localhost"); err != nil {
			return p, true, err
		}
	}
	return p, true, s.Creds.Delete(key)
}

// revokeOthers removes the privileges every managed account except the
// site's own holds on database. DROP DATABASE leaves them behind; the
// site's account goes with DROP USER.
func (s Server) revokeOthers(ctx context.Context, database, siteUser string) error {
	listing, err := s.List(ctx)
	if err != nil {
		return err
	}
	for _, g := range listing.Grants {
		if g.DB != database || g.User == siteUser && g.Host == "localhost" ||
			listing.Owned.owns("", g.User, g.Host) != nil {
			continue
		}
		if err := s.revokeAll(ctx, database, g.User, g.Host); err != nil {
			return err
		}
	}
	return nil
}
