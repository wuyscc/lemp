package helper

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"meow/internal/core/stack/site"
	"meow/internal/core/txn"
	"meow/internal/panel/helper/rpc"
)

type vhostChange struct {
	steps       []txn.Step
	previousPHP string
}

// applySiteServing prepares the pool and vhost edits that the serving change
// will apply together.
func (s *Server) applySiteServing(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.SiteServingArgs](raw)
	if err != nil {
		return nil, err
	}
	return struct{}{}, s.applyServing(ctx, a)
}

func (s *Server) applyServing(ctx context.Context, a rpc.SiteServingArgs) error {
	if err := checkDomain(a.Domain); err != nil {
		return err
	}
	var vhost vhostChange
	var nextPHP string
	var err error
	if a.Vhost != nil {
		if a.Vhost.Domain != a.Domain {
			return errf(rpc.CodeInvalidArgs, "vhost domain does not match the site")
		}
		nextPHP = a.Vhost.PHP
		a.Vhost.Adopt = a.Adopt
		vhost, err = s.writeVhostSteps(ctx, *a.Vhost)
	} else {
		vhost, err = s.deleteVhostSteps(rpc.DeleteVhostArgs{Domain: a.Domain, Adopt: a.Adopt})
	}
	if err != nil {
		return err
	}
	if (a.Pool == nil) != (nextPHP == "") || a.Pool != nil && (a.Pool.Domain != a.Domain || a.Pool.PHP != nextPHP) {
		return errf(rpc.CodeInvalidArgs, "pool does not match the site and vhost PHP version")
	}
	inv, err := s.loadPHPInventory()
	if err != nil {
		return err
	}
	adapter := helperTxn{s: s, php: inv}
	if a.Vhost != nil {
		adapter.afterNginxReload = s.verifySitePorts(*a.Vhost)
	}
	change := site.ServingChange{Nginx: vhost.steps}
	if a.Pool != nil {
		p, step, err := s.writePoolStep(ctx, inv, *a.Pool)
		if err != nil {
			return err
		}
		change.Pool = site.ServingPoolChange{Version: p.Ver, Edit: step}
	}
	previousPHP := vhost.previousPHP
	if previousPHP == "" {
		previousPHP = a.PreviousPHP
	}
	if previousPHP != "" && previousPHP != nextPHP {
		if p := inv.info(previousPHP); p != nil {
			name := site.PoolName(a.Domain)
			if _, err := os.Lstat(filepath.Join(p.PoolDir, name)); err == nil {
				change.RetiredPool = site.ServingPoolChange{Version: p.Ver, Edit: s.remove(p.PoolDir, name)}
			} else if !errors.Is(err, fs.ErrNotExist) {
				return errf(rpc.CodeIO, err.Error())
			}
		}
	}
	return adapter.transactServing(ctx, change)
}
