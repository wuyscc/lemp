package helper

import (
	"context"
	"encoding/json"
	"path/filepath"

	"meow/internal/core/stack/db"
	"meow/internal/panel/helper/rpc"
)

func (s *Server) dbLoggingGet(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	if err := s.needDB(); err != nil {
		return nil, err
	}
	info, err := s.dbServer().Logging(ctx)
	if err != nil {
		return nil, errf(rpc.CodeExecFailed, err.Error())
	}
	return info, nil
}

func (s *Server) dbLoggingSet(ctx context.Context, raw json.RawMessage) (any, error) {
	update, err := decodeArgs[db.LoggingUpdate](raw)
	if err != nil {
		return nil, err
	}
	if err := update.Validate(); err != nil {
		return nil, errf(rpc.CodeInvalidArgs, err.Error())
	}
	if err := s.needDBNetwork(); err != nil {
		return nil, err
	}
	if err := s.checkDBConfigInclude(); err != nil {
		return nil, err
	}
	path := filepath.Join(filepath.Dir(s.dbNetworkPath()), "zz-meow-logging.cnf")
	info, err := s.dbServer().ApplyLogging(ctx, db.LoggingChange{
		Path: path, Txn: (helperTxn{s: s}).newTxn(),
		Restart: func(ctx context.Context) error {
			_, err := s.run(ctx, rpc.CodeExecFailed, "systemctl", "restart", "--", s.cfg.DB.Service)
			return err
		},
	}, update)
	if he, ok := busyError(err); ok {
		return nil, he
	}
	if err != nil {
		return nil, errf(rpc.CodeExecFailed, err.Error())
	}
	return info, nil
}
