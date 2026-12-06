package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"

	"meow/internal/core/stack/db"
	"meow/internal/core/state"
)

// The helper owns only the socket protocol and the client config for DB
// actions; validation, SQL, ownership and error classification live in
// meow/internal/core/stack/db (see its names.go for the safety model). The
// helper never returns client output: failures report only
// "ERROR <n> (<sqlstate>)".

// OwnedFile is where the databases and accounts created through meow are recorded.
const OwnedFile = db.OwnedFile

// dbServer is the db module bound to this helper's config.
func (s *Server) dbServer() db.Server {
	srv := db.Server{Engine: s.cfg.DB.Engine, Runner: execRunner{s.cfg.Exec}, ClientPath: s.cfg.DB.Client,
		Args: s.dbArgv()}
	if s.ledger != nil { // keep a nil *Ledger out of the interface
		srv.Ledger = s.ledger
	}
	return srv
}

// dbErrRule is the one place a db error kind meets the protocol: the code
// the helper reports and its message. HTTP statuses stay in the server's
// helperErr, keyed by code, because only the code crosses the socket; the one
// db-specific status (409 for "exists") is read back through DBConflictCode.
type dbErrRule struct {
	Code string
	Msg  func(error) string
}

func fixedMsg(m string) func(error) string { return func(error) string { return m } }

func errMsg(err error) string { return err.Error() }

func invalidMsg(err error) string {
	var inv *db.InvalidError
	errors.As(err, &inv)
	return inv.Msg
}

// dbErrTable has a row for every db.ErrKinds entry (dberr_test.go proves it).
var dbErrTable = map[db.ErrKind]dbErrRule{
	db.KindInvalid:     {Code: CodeInvalidArgs, Msg: invalidMsg},
	db.KindNotManaged:  {Code: CodeInvalidArgs, Msg: fixedMsg("object not managed by the panel")},
	db.KindNotOnServer: {Code: CodeInvalidArgs, Msg: fixedMsg("not found on the database server")},
	db.KindExists:      {Code: CodeDBExists, Msg: fixedMsg("already exists")},
	db.KindOwnedWrite:  {Code: CodeIO, Msg: errMsg},
	db.KindClient:      {Code: CodeDBFailed, Msg: errMsg},
	db.KindOther:       {Code: CodeDBFailed, Msg: errMsg},
}

// DBConflictCode reports whether a helper code is the one the table gives
// db.KindExists, which the REST layer answers with 409 on the named field.
func DBConflictCode(code string) bool { return code == dbErrTable[db.KindExists].Code }

// dbErr maps a db module error to the helper's protocol errors.
func dbErr(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	k := db.KindOf(err)
	if (k == db.KindClient || k == db.KindOther) && ctx.Err() != nil {
		return errf(CodeTimeout, "db client: "+ctx.Err().Error())
	}
	r, ok := dbErrTable[k]
	if !ok { // a kind without a row is a bug (dberr_test.go); fail as the generic db error
		return errf(CodeDBFailed, err.Error())
	}
	return errf(r.Code, r.Msg(err))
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
	p, err := db.ParsePrivileges(a.Privileges)
	if err != nil {
		return nil, dbErr(ctx, err)
	}
	return struct{}{}, dbErr(ctx, s.dbServer().Grant(ctx, a.DB, a.User, a.Host, p))
}

func (s *Server) dbGrantRevoke(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB[DBGrantRef](s, raw)
	if err != nil {
		return nil, err
	}
	return struct{}{}, dbErr(ctx, s.dbServer().Revoke(ctx, a.DB, a.User, a.Host))
}

// dbList reads the live server (read-only).
func (s *Server) dbList(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeDB[struct{}](s, raw); err != nil {
		return nil, err
	}
	l, err := s.dbServer().List(ctx)
	if err != nil {
		return nil, dbErr(ctx, err)
	}
	r := DBListResult{Databases: []DBListDatabase{}, Users: []DBListUser{}, Grants: []DBListGrant{}}
	for _, d := range l.Databases {
		r.Databases = append(r.Databases, DBListDatabase{d.Name, d.Charset, d.Collation, d.Managed})
	}
	for _, u := range l.Users {
		r.Users = append(r.Users, DBListUser{u.User, u.Host, u.Managed})
	}
	for _, g := range l.Grants {
		r.Grants = append(r.Grants, DBListGrant{g.DB, g.User, g.Host, g.Privileges})
	}
	return r, nil
}

// dbAdopt records an existing database or account in the ownership ledger.
func (s *Server) dbAdopt(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB[DBAdoptArgs](s, raw)
	if err != nil {
		return nil, err
	}
	switch {
	case a.DB != "" && (a.User != "" || a.Host != ""), a.DB == "" && a.User == "":
		return nil, errf(CodeInvalidArgs, "give either db or user")
	case a.DB != "":
		err = s.dbServer().AdoptDB(ctx, a.DB)
	default:
		err = s.dbServer().AdoptUser(ctx, a.User, a.Host)
	}
	return struct{}{}, dbErr(ctx, err)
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
