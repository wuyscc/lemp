package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"meow/internal/core/stack/db"
	"meow/internal/core/sys"
)

// restrictDBNetwork makes a new install's database server listen on
// 127.0.0.1 only: it writes the panel's network option file (remote access
// off) and restarts the server, rolling back if the server does not report
// the local bind address. A host that already has the file keeps it as it
// is, so a resumed install never reopens or closes the server behind the
// admin's back, and 'meow tune' and 'meow update' never touch it.
func (s *Stack) restrictDBNetwork(ctx context.Context, dry bool) error {
	if s.DB == nil || s.Distro == nil {
		return nil
	}
	engine, service := s.DB.Engine, s.DB.Service
	rel := db.NetworkFile(s.Info.Family, engine)
	path := filepath.Join(s.opts.Root, rel)
	if _, err := os.Lstat(path); err == nil {
		s.info("Keeping the database network setting in %s", rel)
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("reading %s: %w", rel, err)
	}
	if dry {
		if s.opts.UI != nil {
			s.opts.UI.DrySkip("would restrict " + service + " to local connections (" + rel + ")")
		}
		return nil
	}
	// EL's MySQL /etc/my.cnf does not include /etc/my.cnf.d by itself.
	if err := s.Distro.DBConfInclude(ctx, s.Distro.DBConfFile(engine)); err != nil {
		return err
	}
	s.info("Restricting %s to local connections (%s)", service, rel)
	err := s.DB.ApplyNetwork(ctx, db.NetworkChange{
		Path: path, Remote: false, Txn: s.Txn(),
		Restart: func(ctx context.Context) error {
			_, err := s.opts.Runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"restart", service}})
			return err
		},
	})
	if err != nil {
		return err
	}
	if s.opts.UI != nil {
		s.opts.UI.OK("%s listens on 127.0.0.1 only; turn on Remote access in the panel to allow other hosts", service)
	}
	return nil
}
