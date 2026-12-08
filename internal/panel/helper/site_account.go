package helper

import (
	"context"
	"encoding/json"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"meow/internal/core/isolation"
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

type helperDistro struct{ s *Server }

func (d helperDistro) PHPSock(ver string) string {
	for _, p := range d.s.cfg.PHP {
		if p.Ver == ver {
			return filepath.Join(p.SockDir, "www.sock")
		}
	}
	return ""
}

func (d helperDistro) PHPPoolFile(ver string) string {
	for _, p := range d.s.cfg.PHP {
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
	t := helperTxn{s: s}
	return txn.New(t, nil, t, t)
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
		SitesRoot:  s.cfg.SitesRoot,
		Labels:     helperDistro{s: s},
	}
}

func (s *Server) siteManager() *site.Manager {
	host := s.isolationHost()
	return &site.Manager{
		Runner:    s.cfg.Runner,
		Distro:    helperDistro{s: s},
		Layout:    host.Layout,
		State:     state.Store{Root: s.cfg.Root},
		Txn:       host.Txn,
		Env:       state.Env{PHP: s.cfg.PHP, WebUser: s.cfg.WebUser, SitesRoot: s.cfg.SitesRoot},
		Isolation: &host,
		Accounts:  s.accounts(),
		Lookup:    s.cfg.LookupUser,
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
	if !s.isolationHost().Enabled() {
		return nil, errf(rpc.CodeIsolationOff, "run 'sudo meow isolation enable' first")
	}
	e, paths, err := s.siteManager().Prepare(ctx, a.Domain, a.User)
	if err != nil {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "is not empty"):
			return nil, &rpc.Error{Code: rpc.CodeSiteFilesExist, Field: "domain", Message: msg}
		case strings.Contains(msg, "is already taken"), strings.Contains(msg, "already belongs to"):
			return nil, &rpc.Error{Code: rpc.CodeUserTaken, Field: "user", Message: msg}
		default:
			return nil, errf(rpc.CodeExecFailed, msg)
		}
	}
	return rpc.SiteInfo{Domain: e.Domain, User: e.User, Dir: paths.Base}, nil
}

func (s *Server) siteRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.SiteRemoveArgs](raw)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidDomain(a.Domain) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	if err := s.siteManager().Release(ctx, a.Domain); err != nil {
		return nil, errf(rpc.CodeExecFailed, err.Error())
	}
	return struct{}{}, nil
}
