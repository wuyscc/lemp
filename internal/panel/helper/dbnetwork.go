package helper

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"meow/internal/core/stack/db"
	"meow/internal/panel/helper/rpc"
)

// Remote access for the database server (docs/adr/0001-locking.md, "The
// database network restart"). The panel owns one option file
// (db.NetworkFile); db.network_set rewrites it and restarts the server under
// the configuration lock, the lock tune's database restart takes, and
// restores the previous file if the server does not come back with the
// asked bind address. The panel itself does not use this server (its own
// data is SQLite behind dbsocket), so the restart cannot drop the reply.

// dbNetworkPath is the network option file under cfg.Root.
func (s *Server) dbNetworkPath() string {
	return filepath.Join(s.cfg.Root, s.cfg.DBNetworkFile)
}

func (s *Server) needDBNetwork() error {
	if err := s.needDB(); err != nil {
		return err
	}
	if s.cfg.DBNetworkFile == "" || !s.units[s.cfg.DB.Service] {
		return errf(rpc.CodeInvalidArgs, "the database server's network settings are not configured")
	}
	return nil
}

func (s *Server) dbNetworkGet(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	if err := s.needDBNetwork(); err != nil {
		return nil, err
	}
	return s.dbNetworkInfo(ctx)
}

// dbNetworkInfo reads the option file, the running server and the firewall.
// A server that cannot be asked leaves Live nil.
func (s *Server) dbNetworkInfo(ctx context.Context) (rpc.DBNetworkInfo, error) {
	setting, err := db.ReadNetwork(s.dbNetworkPath())
	if err != nil {
		return rpc.DBNetworkInfo{}, errf(rpc.CodeIO, "reading the network option file: "+err.Error())
	}
	info := rpc.DBNetworkInfo{Engine: s.cfg.DB.Engine, File: s.cfg.DBNetworkFile, Setting: string(setting)}
	if n, err := s.dbServer().Network(ctx); err == nil {
		info.Live = liveOf(n)
	} else if ctx.Err() != nil {
		return rpc.DBNetworkInfo{}, errf(rpc.CodeTimeout, "db client: "+ctx.Err().Error())
	}
	fw, err := s.dbFirewallHint(ctx, portOf(info.Live))
	if err != nil {
		return rpc.DBNetworkInfo{}, err
	}
	info.Firewall = &fw
	return info, nil
}

// dbNetworkApplied is the state after a change that took: the server
// already reported the asked bind address, so a failing read here (the
// firewall probe, a slow client near the deadline) leaves that part unknown
// instead of turning the change into an error.
func (s *Server) dbNetworkApplied(ctx context.Context, remote bool) rpc.DBNetworkInfo {
	setting := db.NetworkLocal
	if remote {
		setting = db.NetworkRemote
	}
	info := rpc.DBNetworkInfo{Engine: s.cfg.DB.Engine, File: s.cfg.DBNetworkFile, Setting: string(setting)}
	if n, err := s.dbServer().Network(ctx); err == nil {
		info.Live = liveOf(n)
	}
	if fw, err := s.dbFirewallHint(ctx, portOf(info.Live)); err == nil {
		info.Firewall = &fw
	}
	return info
}

func liveOf(n db.NetworkStatus) *rpc.DBNetworkLive {
	return &rpc.DBNetworkLive{BindAddress: n.BindAddress, Port: n.Port, SkipNetworking: n.SkipNetworking,
		XPlugin: n.XPlugin, XBindAddress: n.XBindAddress, XPort: n.XPort, Public: n.Public()}
}

func portOf(l *rpc.DBNetworkLive) int {
	if l != nil && l.Port > 0 {
		return l.Port
	}
	return 3306
}

// dbFirewallHint reuses the Security page's ufw and firewalld probes.
func (s *Server) dbFirewallHint(ctx context.Context, port int) (rpc.DBFirewallHint, error) {
	p := strconv.Itoa(port)
	for _, probe := range []func(context.Context) (rpc.FirewallBackend, error){s.probeUFW, s.probeFirewalld} {
		b, err := probe(ctx)
		if err != nil {
			return rpc.DBFirewallHint{}, err
		}
		if !b.Active {
			continue
		}
		h := rpc.DBFirewallHint{Active: true, Backend: b.Name}
		for _, r := range append(append([]string{}, b.Ports...), b.Services...) {
			first, _, _ := strings.Cut(r, " ")
			num, _, _ := strings.Cut(first, "/")
			if num == p || strings.EqualFold(first, "mysql") {
				h.PortRule = true
			}
		}
		return h, nil
	}
	return rpc.DBFirewallHint{}, nil
}

// elInclude is the line EL's /etc/my.cnf needs to read /etc/my.cnf.d
// (MariaDB ships it; meow install's tuning adds it for MySQL).
var elInclude = regexp.MustCompile(`(?m)^[ \t]*!includedir[ \t]+/etc/my\.cnf\.d/?[ \t]*$`)

// checkDBConfigInclude checks the RHEL include used by Meow's database files.
func (s *Server) checkDBConfigInclude() error {
	if strings.HasPrefix(s.cfg.DBNetworkFile, "/etc/my.cnf.d/") {
		b, err := os.ReadFile(filepath.Join(s.cfg.Root, "/etc/my.cnf"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return errf(rpc.CodeIO, "reading /etc/my.cnf: "+err.Error())
		}
		if err == nil && !elInclude.Match(b) {
			return errf(rpc.CodeExecFailed, "/etc/my.cnf does not include /etc/my.cnf.d; run 'sudo meow tune' first")
		}
	}
	return nil
}

func (s *Server) dbNetworkSet(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.DBNetworkArgs](raw)
	if err != nil {
		return nil, err
	}
	if a.Remote == nil {
		return nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "remote", Message: "is required"}
	}
	if err := s.needDBNetwork(); err != nil {
		return nil, err
	}
	path := s.dbNetworkPath()
	// A file edited by hand is the admin's: never overwrite it.
	if setting, err := db.ReadNetwork(path); err != nil {
		return nil, errf(rpc.CodeIO, "reading the network option file: "+err.Error())
	} else if setting == db.NetworkCustom {
		return nil, errf(rpc.CodeDBNetworkEdited, s.cfg.DBNetworkFile+" was edited by hand; the panel leaves it alone")
	}
	if err := s.checkDBConfigInclude(); err != nil {
		return nil, err
	}
	service := s.cfg.DB.Service
	err = s.dbServer().ApplyNetwork(ctx, db.NetworkChange{
		Path: path, Remote: *a.Remote, Txn: (helperTxn{s: s}).newTxn(),
		Restart: func(ctx context.Context) error {
			_, err := s.run(ctx, rpc.CodeExecFailed, "systemctl", "restart", "--", service)
			return err
		},
	})
	if he, ok := busyError(err); ok {
		return nil, he
	}
	if db.NetworkNotTaken(err) {
		return nil, errf(rpc.CodeDBNetworkNotTaken, err.Error())
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, errf(rpc.CodeTimeout, "db.network_set: "+ctx.Err().Error())
		}
		return nil, errf(rpc.CodeIO, err.Error())
	}
	return s.dbNetworkApplied(ctx, *a.Remote), nil
}
