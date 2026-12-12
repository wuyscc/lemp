package helper

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/txn"
	"meow/internal/panel/helper/rpc"
)

func lookupUser(name string) (uid, gid int, err error) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, err
	}
	if uid, err = strconv.Atoi(u.Uid); err != nil {
		return 0, 0, err
	}
	gid, err = strconv.Atoi(u.Gid)
	return uid, gid, err
}

type helperDistro struct {
	s   *Server
	php []state.PHP
}

func (d helperDistro) PHPSock(ver string) string {
	for _, p := range d.php {
		if p.Ver == ver {
			return filepath.Join(p.SockDir, "www.sock")
		}
	}
	return ""
}

func (d helperDistro) PHPPoolFile(ver string) string {
	for _, p := range d.php {
		if p.Ver == ver {
			return filepath.Join(p.PoolDir, "www.conf")
		}
	}
	return ""
}

func (d helperDistro) SELinuxPath(ctx context.Context, dir, _ string) error {
	if !d.s.cfg.SELinux {
		return nil
	}
	_, err := d.s.cfg.Runner.Run(ctx, d.s.cmd("restorecon", "-R", dir))
	return err
}

func (s *Server) phpService(ver string) string {
	for _, p := range s.cfg.PHP {
		if p.Ver == ver {
			return p.FPMService
		}
	}
	return "php" + ver + "-fpm"
}

func (s *Server) txn() *txn.Txn {
	return helperTxn{s: s}.newTxn()
}

func (s *Server) accounts() isolation.Accounts {
	if s.cfg.Accounts != nil {
		return s.cfg.Accounts
	}
	return isolation.Remote{Runner: s.cfg.Runner, Root: s.cfg.Root}
}

func (s *Server) isolationHost() isolation.Host {
	return isolation.Host{
		Runner:     s.cfg.Runner,
		Root:       s.cfg.Root,
		Layout:     nginx.Layout{Dir: filepath.Dir(s.cfg.NginxDir)},
		Txn:        s.txn(),
		PHP:        s.cfg.PHP,
		PHPService: s.phpService,
		Labels:     helperDistro{s: s, php: s.cfg.PHP},
	}
}

func (s *Server) siteManager(versions []state.PHP) *site.Manager {
	host := s.isolationHost()
	adapter := helperTxn{s: s, sitePHP: make(map[string]*state.PHP, len(versions))}
	for _, php := range versions {
		adapter.sitePHP[php.Ver] = &php
	}
	host.Txn = adapter.newTxn()
	return &site.Manager{
		Runner:       s.cfg.Runner,
		Distro:       helperDistro{s: s, php: versions},
		Layout:       host.Layout,
		State:        state.Store{Root: s.cfg.Root},
		Txn:          host.Txn,
		Env:          state.Env{PHP: versions, WebUser: s.cfg.WebUser},
		BasicAuthDir: s.cfg.HtpasswdDir,
		ScheduleDir:  s.cfg.CronDir,
		Isolation:    &host,
		Accounts:     s.accounts(),
		Lookup:       s.cfg.LookupUser,
		Resolver:     s.resolver(),
	}
}

func (s *Server) registeredSite(domain string) (isolation.Entry, isolation.Paths, error) {
	e, ok, err := isolation.RegistryAt(s.cfg.Root).Get(domain)
	if err != nil {
		return isolation.Entry{}, isolation.Paths{}, errf(rpc.CodeInternal, err.Error())
	}
	if !ok {
		return isolation.Entry{}, isolation.Paths{}, errf(rpc.CodeNotFound, "site not found")
	}
	paths, err := isolation.PathsFor(s.cfg.Root, domain)
	if err != nil {
		return isolation.Entry{}, isolation.Paths{}, errf(rpc.CodeInvalidArgs, err.Error())
	}
	return e, paths, nil
}

func (s *Server) siteCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.SiteCreateArgs](raw)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidDomain(a.Domain) {
		return nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "domain", Message: "invalid domain"}
	}
	if a.User != "" && !isolation.ValidUser(a.User) {
		return nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "user", Message: "invalid system user name"}
	}
	if a.CreationKey != "" && !isolation.ValidCreationKey(a.CreationKey) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid site creation key")
	}
	if !s.isolationHost().Enabled() {
		return nil, errf(rpc.CodeIsolationOff, "run 'sudo meow install' first")
	}
	e, paths, reused, err := s.siteManager(s.cfg.PHP).PrepareForCreation(ctx, a.Domain, a.User, a.CreationKey)
	if err != nil {
		if he, ok := busyError(err); ok {
			return nil, he
		}
		msg := err.Error()
		switch {
		case strings.Contains(msg, "is not empty"):
			return nil, &rpc.Error{Code: rpc.CodeSiteFilesExist, Field: "domain", Message: msg}
		case strings.Contains(msg, "is already taken"), strings.Contains(msg, "already belongs to"), strings.Contains(msg, "already prepared with user"):
			return nil, &rpc.Error{Code: rpc.CodeUserTaken, Field: "user", Message: msg}
		default:
			return nil, errf(rpc.CodeExecFailed, msg)
		}
	}
	return rpc.SiteInfo{HostID: e.ID, Domain: e.Domain, User: e.User, Dir: paths.Base, Reused: reused}, nil
}

func (s *Server) siteDatabase(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.SiteDatabaseArgs](raw)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidDomain(args.Domain) || !isolation.ValidCreationKey(args.CreationKey) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid site creation identity")
	}
	entry, _, err := s.registeredSite(args.Domain)
	if err != nil {
		return nil, err
	}
	if isolation.CheckCreation(entry, args.CreationKey) != nil {
		return nil, errf(rpc.CodeInvalidArgs, "site creation identity does not match")
	}
	if err := s.needDB(); err != nil {
		return nil, err
	}
	server := s.dbServer()
	server.Creds = s.cfg.CredsStore
	if server.Creds != nil {
		// The request holds s.mu, so wait for the site database lock only
		// within the panel budget and answer busy naming the holder, rather
		// than letting Provision wait its CLI default past the deadline.
		lockCtx, unlock, he := s.lock(ctx, siteDBLock, server.Creds.Path)
		if he != nil {
			return nil, he
		}
		defer unlock()
		ctx = lockCtx
	}
	result, err := server.Provision(ctx, args.Domain, db.SiteOptions{Name: args.DBName, User: args.DBUser, Creation: args.CreationKey})
	var fieldErr *db.SiteFieldFailure
	if errors.As(err, &fieldErr) && errors.Is(err, db.ErrExists) {
		return nil, &rpc.Error{Code: rpc.CodeDBExists, Field: fieldErr.Field, Message: "name is already in use on the database server"}
	}
	if errors.As(err, &fieldErr) && db.KindOf(err) == db.KindInvalid {
		return nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: fieldErr.Field, Message: fieldErr.Err.Error()}
	}
	return result, dbErr(ctx, err)
}

func (s *Server) siteIdentity(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.SiteIdentityArgs](raw)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidDomain(args.Domain) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	entry, _, err := s.registeredSite(args.Domain)
	if err != nil {
		return nil, err
	}
	if entry.User != args.User || entry.State != isolation.StateActive {
		return nil, errf(rpc.CodeConflict, "site account does not match the panel record")
	}
	return entry.ID, nil
}

func (s *Server) siteRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.SiteRemoveArgs](raw)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidDomain(a.Domain) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	if a.HostID != "" && !isolation.ValidID(a.HostID) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid site identity")
	}
	if a.CreationKey != "" && (!isolation.ValidCreationKey(a.CreationKey) ||
		a.HostID != "" || a.User != "" || a.DeleteFiles || a.DeleteDatabase || a.Adopted) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid creation cleanup")
	}
	if a.DeleteFiles && a.HostID == "" {
		return nil, errf(rpc.CodeInvalidArgs, "file deletion requires a site identity")
	}
	if a.DeleteDatabase && a.HostID == "" {
		return nil, errf(rpc.CodeInvalidArgs, "database deletion requires a site identity")
	}
	opts := site.Retirement{
		HostID: a.HostID, User: a.User, CreationKey: a.CreationKey,
		DeleteFiles: a.DeleteFiles, DeleteDatabase: a.DeleteDatabase, Adopted: a.Adopted,
		Panel: a.CreationKey == "",
	}
	inventory, err := s.loadPHPInventory()
	if err != nil {
		return nil, err
	}
	manager := s.siteManager(inventory.versions)
	if a.DeleteDatabase && s.needDB() == nil && s.cfg.CredsStore != nil {
		// The drop runs under the site lock and s.mu, so DropSite waits for
		// the site database lock only within the panel budget and answers
		// busy naming the holder (-1: fail fast, as dbuser.set_password).
		server := s.dbServer()
		server.Creds = s.cfg.CredsStore
		server.CredsWait = cmp.Or(s.lockWait(ctx, siteDBLock), -1)
		manager.DB = server
	}
	retired, err := manager.Retire(ctx, a.Domain, opts)
	switch {
	case err == nil:
		return siteRemoveResult(ctx, retired), nil
	case errors.Is(err, site.ErrSiteIdentityChanged):
		return nil, errf(rpc.CodeSiteIdentityChanged, err.Error())
	case errors.Is(err, site.ErrConflict):
		return nil, mapOwnershipErr(err)
	default:
		return nil, transactionError(ctx, err)
	}
}

// siteRemoveResult reports a dropped database, or why the drop failed in
// the words the protocol uses for that db error (never client output).
func siteRemoveResult(ctx context.Context, retired site.Retired) rpc.SiteRemoveResult {
	var out rpc.SiteRemoveResult
	if p := retired.Database; p != nil {
		out.Database = &rpc.SiteDatabaseRef{Name: p.Name, User: p.User}
	}
	if kept := retired.DatabaseKept; kept != nil {
		reason := kept.Err.Error()
		if he, ok := busyError(kept.Err); ok {
			reason = he.Message
		} else if de, ok := dbErr(ctx, kept.Err).(*rpc.Error); ok {
			reason = de.Message
		}
		what := "The database created with the site"
		if kept.Name != "" {
			what = "Database " + kept.Name + " or user " + kept.User
		}
		out.DatabaseWarning = what + " may be only partly dropped: " + reason + ". The Databases page may list a database that no longer exists until you select Refresh."
	}
	return out
}

// siteLinkedDatabase names the database created with a site while the
// ownership ledger still holds it; otherwise it answers null.
func (s *Server) siteLinkedDatabase(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.DomainArgs](raw)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidDomain(a.Domain) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	if s.needDB() != nil || s.cfg.CredsStore == nil || s.ledger == nil {
		return nil, nil
	}
	entry, _, err := s.registeredSite(a.Domain)
	if he, ok := err.(*rpc.Error); ok && he.Code == rpc.CodeNotFound {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	p, ok, err := site.LinkedDatabase(s.cfg.CredsStore, entry)
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	if !ok || s.ledger.Owns(p.Name, "", "") != nil {
		return nil, nil
	}
	return &rpc.SiteDatabaseRef{Name: p.Name, User: p.User}, nil
}
