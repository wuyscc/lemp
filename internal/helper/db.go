package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"

	"meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/core/sys"
)

// The helper owns only the socket protocol and the client config for DB
// actions; validation, SQL, ownership and error classification live in
// meow/internal/core/stack/db (see its names.go for the safety model). The
// helper never returns client output: failures report only
// "ERROR <n> (<sqlstate>)".

// OwnedFile is where the databases and accounts created through meow are recorded.
const OwnedFile = db.OwnedFile

// dbRunner adapts the helper's Executor to the sys.Runner the db module uses.
type dbRunner struct{ x Executor }

func (r dbRunner) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	var in []byte
	if c.Stdin != nil {
		in, _ = io.ReadAll(c.Stdin)
	}
	out, err := r.x.RunInput(ctx, in, c.Name, c.Args...)
	return sys.Result{Stdout: out}, err
}

// dbServer is the db module bound to this helper's config.
func (s *Server) dbServer() db.Server {
	return db.Server{Engine: s.cfg.DB.Engine, Runner: dbRunner{s.cfg.Exec}, ClientPath: s.cfg.DB.Client,
		Args: s.dbArgv(), Ledger: s.ledger}
}

// dbErr maps a db module error to the helper's protocol errors.
func dbErr(ctx context.Context, err error) error {
	var inv *db.InvalidError
	var ce *db.ClientError
	var ow *db.OwnedWriteError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &inv):
		return errf(CodeInvalidArgs, inv.Msg)
	case errors.Is(err, db.ErrNotManaged):
		return errf(CodeInvalidArgs, "object not managed by the panel")
	case errors.Is(err, db.ErrExists):
		return errf(CodeDBExists, "already exists")
	case errors.As(err, &ow):
		return errf(CodeIO, ow.Error())
	case ctx.Err() != nil:
		return errf(CodeTimeout, "db client: "+ctx.Err().Error())
	case errors.As(err, &ce):
		return errf(CodeDBFailed, ce.Error())
	}
	return errf(CodeDBFailed, err.Error())
}

func (s *Server) needDB() error {
	if s.cfg.DB.Engine == "" {
		return errf(CodeInvalidArgs, "no database engine configured")
	}
	return nil
}

// decodeDB decodes args for a DB action; nothing executes unless that and
// the engine check pass. The db module validates the fields itself.
func decodeDB[T any](s *Server, raw json.RawMessage) (T, error) {
	a, err := decodeArgs[T](raw)
	if err != nil {
		return a, err
	}
	return a, s.needDB()
}

func (s *Server) dbCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB[DBCreateArgs](s, raw)
	if err != nil {
		return nil, err
	}
	return struct{}{}, dbErr(ctx, s.dbServer().CreateDB(ctx, a.Name, a.Charset, a.Collation))
}

func (s *Server) dbDrop(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB[DBNameArgs](s, raw)
	if err != nil {
		return nil, err
	}
	return struct{}{}, dbErr(ctx, s.dbServer().DropDB(ctx, a.Name))
}

func (s *Server) dbUserCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB[DBUserArgs](s, raw)
	if err != nil {
		return nil, err
	}
	return struct{}{}, dbErr(ctx, s.dbServer().CreateUser(ctx, a.User, a.Host, a.Password))
}

func (s *Server) dbUserSetPassword(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB[DBUserArgs](s, raw)
	if err != nil {
		return nil, err
	}
	return struct{}{}, dbErr(ctx, s.dbServer().SetPassword(ctx, a.User, a.Host, a.Password))
}

func (s *Server) dbUserDrop(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB[DBUserRef](s, raw)
	if err != nil {
		return nil, err
	}
	return struct{}{}, dbErr(ctx, s.dbServer().DropUser(ctx, a.User, a.Host))
}

func (s *Server) dbGrantSet(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB[DBGrantArgs](s, raw)
	if err != nil {
		return nil, err
	}
	// The wire format carries a preset name; a custom list comes with the panel gaps.
	return struct{}{}, dbErr(ctx, s.dbServer().Grant(ctx, a.DB, a.User, a.Host, db.Privileges{Preset: a.Privileges}))
}

func (s *Server) dbGrantRevoke(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB[DBGrantRef](s, raw)
	if err != nil {
		return nil, err
	}
	return struct{}{}, dbErr(ctx, s.dbServer().Revoke(ctx, a.DB, a.User, a.Host))
}

var clientRe = regexp.MustCompile(`^(mariadb|mysql|(/[A-Za-z0-9._-]+)+)$`)

func checkDBConfig(d state.DB) error {
	if d.Engine == "" {
		return nil
	}
	ok := (d.Engine == "mariadb" || d.Engine == "mysql") && clientRe.MatchString(d.Client) &&
		cleanAbs(d.Socket) && (d.DefaultsFile == "" || cleanAbs(d.DefaultsFile))
	if !ok {
		return fmt.Errorf("helper: invalid db config %+v", d)
	}
	return nil
}

func cleanAbs(p string) bool {
	return safeRe.MatchString(p) && filepath.IsAbs(p) && filepath.Clean(p) == p
}

// dbArgv is the client argv after the binary name. --defaults-extra-file
// must come first; it only names a root-owned file (password stays out of argv).
func (s *Server) dbArgv() []string {
	var a []string
	if s.cfg.DB.DefaultsFile != "" {
		a = append(a, "--defaults-extra-file="+s.cfg.DB.DefaultsFile)
	}
	return append(a, "--protocol=SOCKET", "--socket="+s.cfg.DB.Socket, "--user=root",
		"--batch", "--skip-column-names", "--default-character-set=utf8mb4")
}
