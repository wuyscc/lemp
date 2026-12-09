package helper

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"meow/internal/core/state"
	"meow/internal/core/txn"
	"meow/internal/panel/helper/rpc"
)

type vhostChange struct {
	steps       []txn.Step
	previousPHP string
}

// applySiteServing changes the pool and vhost together. The new pool is
// loaded before nginx switches sockets, and the previous pool is retired last.
func (s *Server) applySiteServing(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.SiteServingArgs](raw)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidDomain(a.Domain) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	var vhost vhostChange
	var nextPHP string
	if a.Vhost != nil {
		if a.Vhost.Domain != a.Domain {
			return nil, errf(rpc.CodeInvalidArgs, "vhost domain does not match the site")
		}
		nextPHP = a.Vhost.PHP
		a.Vhost.Adopt = a.Adopt
		vhost, err = s.writeVhostSteps(ctx, *a.Vhost)
	} else {
		vhost, err = s.deleteVhostSteps(rpc.DeleteVhostArgs{Domain: a.Domain, Adopt: a.Adopt})
	}
	if err != nil {
		return nil, err
	}
	if (a.Pool == nil) != (nextPHP == "") || a.Pool != nil && (a.Pool.Domain != a.Domain || a.Pool.PHP != nextPHP) {
		return nil, errf(rpc.CodeInvalidArgs, "pool does not match the site and vhost PHP version")
	}
	adapter := helperTxn{s: s, sitePHP: make(map[string]*state.PHP, 2)}
	if a.Vhost != nil {
		adapter.afterNginxReload = s.verifySitePorts(*a.Vhost)
	}
	var steps []txn.Step
	var targets []string
	if a.Pool != nil {
		p, step, err := s.writePoolStep(ctx, *a.Pool)
		if err != nil {
			return nil, err
		}
		adapter.sitePHP[p.Ver] = p
		steps = append(steps, step)
		targets = append(targets, "php-fpm:"+p.Ver)
	}
	steps = append(steps, vhost.steps...)
	targets = append(targets, "nginx")
	previousPHP := vhost.previousPHP
	if previousPHP == "" {
		previousPHP = a.PreviousPHP
	}
	if previousPHP != "" && previousPHP != nextPHP {
		p, err := s.phpInfo(previousPHP)
		if err != nil {
			return nil, err
		}
		if p != nil {
			name := poolFile(a.Domain)
			if _, err := os.Lstat(filepath.Join(p.PoolDir, name)); err == nil {
				adapter.sitePHP[p.Ver] = p
				steps = append(steps, s.remove(p.PoolDir, name))
				targets = append(targets, "php-fpm:"+p.Ver)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, errf(rpc.CodeIO, err.Error())
			}
		}
	}
	return struct{}{}, adapter.transact(ctx, steps, targets...)
}
