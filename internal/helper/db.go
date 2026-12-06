package helper

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"meow/internal/core/state"
)

// SQL safety model. The helper builds every statement from typed fields:
//   - Identifiers (database and user names) must match identRe: lowercase
//     ASCII letters, digits and '_'. They are then backtick-quoted (databases)
//     or single-quoted (user names in 'user'@'host'); no character in the
//     allowlist can end a quoted token, start a comment or escape anything.
//   - In GRANT/REVOKE, '_' in a database name is a LIKE wildcard ("shop_a"
//     would also match "shopXa"), so it is escaped as "\_" there.
//   - Hosts and privilege sets come from fixed enums; privileges are always
//     scoped to one database (`db`.*): never global, never GRANT OPTION.
//   - Passwords: neither engine accepts a hex literal (X'..') in IDENTIFIED BY
//     (the grammar wants a quoted string), so instead the password alphabet is
//     restricted to printable ASCII without space, quotes ('"`) and backslash.
//     A single-quoted literal of such a string cannot be terminated or escaped
//     early regardless of sql_mode (NO_BACKSLASH_ESCAPES, ANSI_QUOTES) or
//     connection charset, so it is embedded verbatim.
//   - GRANT never creates accounts: on MariaDB every GRANT script first adds
//     NO_AUTO_CREATE_USER to the session sql_mode (MySQL 8 never auto-creates
//     and has no such mode). REVOKE runs on its own and only ERROR 1141
//     ("no such grant") is tolerated.
//   - Ownership: the helper keeps its own list of the databases and accounts
//     it created (owned.go) and refuses to drop, alter or grant on anything
//     else, independent of the panel's registry.
//   - SQL goes to the client on stdin, never in argv; the client connects as
//     root over the unix socket. Client output is never returned: failures
//     report only "ERROR <n> (<sqlstate>)" so a password quoted back in an
//     error message cannot leak.

var (
	identRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	passRe  = regexp.MustCompile(`^[A-Za-z0-9!#$%&()*+,./:;<=>?@\[\]^_{|}~-]{8,128}$`)
	sqlErr  = regexp.MustCompile(`ERROR ([0-9]{4,5}) \(([0-9A-Z]{5})\)`)
)

const (
	MinDBPassword = 8
	MaxDBPassword = 128
	MaxDBIdent    = 32
)

// reserved names the panel may never use as a database or user name: system
// schemas and accounts (others like mariadb.sys or debian-sys-maint already
// fail identRe).
var reserved = []string{"mysql", "information_schema", "performance_schema", "sys", "test",
	"root", "mariadb", "public", "none"}

// ReservedDBPrefix: legacy installs seed mysql.db with `test\_%` rows open
// to every account, so no panel database may start with it.
const ReservedDBPrefix = "test_"

// ReservedNames lists the denied names (for UI hints).
func ReservedNames() []string { return slices.Clone(reserved) }

// DBHosts are the only hosts a panel user may connect from.
var DBHosts = []string{"localhost", "127.0.0.1"}

// Charsets maps each allowed charset to its allowed collations; the first is the default.
var Charsets = map[string][]string{
	"utf8mb4": {"utf8mb4_unicode_ci", "utf8mb4_general_ci", "utf8mb4_unicode_520_ci", "utf8mb4_bin"},
	"latin1":  {"latin1_swedish_ci", "latin1_general_ci", "latin1_bin"},
}

// Privileges maps preset names to the privilege list granted on `db`.*.
var Privileges = map[string]string{
	"read_only":  "SELECT, SHOW VIEW",
	"read_write": "SELECT, INSERT, UPDATE, DELETE, CREATE TEMPORARY TABLES, LOCK TABLES, EXECUTE, SHOW VIEW",
	"all":        "ALL PRIVILEGES",
}

func ValidDBName(n string) bool {
	return identRe.MatchString(n) && !slices.Contains(reserved, n) && !strings.HasPrefix(n, ReservedDBPrefix)
}
func ValidDBUser(n string) bool     { return identRe.MatchString(n) && !slices.Contains(reserved, n) }
func ValidDBPassword(p string) bool { return passRe.MatchString(p) }
func ValidDBHost(h string) bool     { return slices.Contains(DBHosts, h) }
func ValidCollation(charset, collation string) bool {
	return slices.Contains(Charsets[charset], collation)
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

// execSQL feeds script to the DB client on stdin. existsErr is the server
// error number meaning "already exists" for this statement; okErr is one
// that counts as success ("" = none). Callers pass okErr only for a script
// of a single statement, so no other statement can be skipped by it.
func (s *Server) execSQL(ctx context.Context, script, existsErr, okErr string) error {
	out, err := s.cfg.Exec.RunInput(ctx, []byte(script), s.cfg.DB.Client, s.dbArgv()...)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return errf(CodeTimeout, "db client: "+ctx.Err().Error())
	}
	m := sqlErr.FindSubmatch(out)
	if m == nil {
		return errf(CodeDBFailed, "db client failed: "+err.Error())
	}
	switch string(m[1]) {
	case existsErr:
		return errf(CodeDBExists, "already exists")
	case okErr:
		return nil
	}
	return errf(CodeDBFailed, fmt.Sprintf("db client failed: ERROR %s (%s)", m[1], m[2]))
}

func (s *Server) needDB() error {
	if s.cfg.DB.Engine == "" {
		return errf(CodeInvalidArgs, "no database engine configured")
	}
	return nil
}

// decodeDB decodes args for a DB action and runs check; nothing executes
// unless both pass.
func decodeDB[T any](s *Server, raw json.RawMessage, check func(T) string) (T, error) {
	a, err := decodeArgs[T](raw)
	if err != nil {
		return a, err
	}
	if err := s.needDB(); err != nil {
		return a, err
	}
	if m := check(a); m != "" {
		return a, errf(CodeInvalidArgs, m)
	}
	return a, nil
}

func checkUser(user, host string) string {
	switch {
	case !ValidDBUser(user):
		return "invalid or reserved user name"
	case !ValidDBHost(host):
		return "host must be localhost or 127.0.0.1"
	}
	return ""
}

func account(user, host string) string { return "'" + user + "'@'" + host + "'" }

// grantDB quotes a database name for GRANT/REVOKE, escaping the '_' wildcard.
func grantDB(name string) string { return "`" + strings.ReplaceAll(name, "_", `\_`) + "`.*" }

func (s *Server) dbCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB(s, raw, func(a DBCreateArgs) string {
		switch {
		case !ValidDBName(a.Name):
			return "invalid or reserved database name"
		case !ValidCollation(a.Charset, a.Collation):
			return "unsupported charset or collation"
		}
		return ""
	})
	if err != nil {
		return nil, err
	}
	sql := fmt.Sprintf("CREATE DATABASE `%s` CHARACTER SET %s COLLATE %s;\n", a.Name, a.Charset, a.Collation)
	if err := s.execSQL(ctx, sql, "1007", ""); err != nil {
		return nil, err
	}
	return struct{}{}, s.own(ctx, func(o *owned) { o.add(&o.DBs, a.Name) }, "DROP DATABASE IF EXISTS `"+a.Name+"`;\n")
}

func (s *Server) dbDrop(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB(s, raw, func(a DBNameArgs) string {
		if !ValidDBName(a.Name) {
			return "invalid or reserved database name"
		}
		return ""
	})
	if err == nil {
		err = s.owns(a.Name, "", "")
	}
	if err != nil {
		return nil, err
	}
	if err := s.execSQL(ctx, "DROP DATABASE IF EXISTS `"+a.Name+"`;\n", "", ""); err != nil {
		return nil, err
	}
	return struct{}{}, s.own(ctx, func(o *owned) { o.remove(&o.DBs, a.Name) }, "")
}

func checkUserPass(a DBUserArgs) string {
	if m := checkUser(a.User, a.Host); m != "" {
		return m
	}
	if !ValidDBPassword(a.Password) {
		return "password must be 8-128 printable ASCII characters without spaces, quotes or backslashes"
	}
	return ""
}

func (s *Server) dbUserCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB(s, raw, checkUserPass)
	if err != nil {
		return nil, err
	}
	if err := s.execSQL(ctx, "CREATE USER "+account(a.User, a.Host)+" IDENTIFIED BY '"+a.Password+"';\n", "1396", ""); err != nil {
		return nil, err
	}
	return struct{}{}, s.own(ctx, func(o *owned) { o.add(&o.Users, ownedUser(a.User, a.Host)) },
		"DROP USER IF EXISTS "+account(a.User, a.Host)+";\n")
}

func (s *Server) dbUserSetPassword(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB(s, raw, checkUserPass)
	if err == nil {
		err = s.owns("", a.User, a.Host)
	}
	if err != nil {
		return nil, err
	}
	return struct{}{}, s.execSQL(ctx, "ALTER USER "+account(a.User, a.Host)+" IDENTIFIED BY '"+a.Password+"';\n", "", "")
}

func (s *Server) dbUserDrop(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB(s, raw, func(a DBUserRef) string { return checkUser(a.User, a.Host) })
	if err == nil {
		err = s.owns("", a.User, a.Host)
	}
	if err != nil {
		return nil, err
	}
	if err := s.execSQL(ctx, "DROP USER IF EXISTS "+account(a.User, a.Host)+";\n", "", ""); err != nil {
		return nil, err
	}
	return struct{}{}, s.own(ctx, func(o *owned) { o.remove(&o.Users, ownedUser(a.User, a.Host)) }, "")
}

func checkGrant(db, user, host string) string {
	if !ValidDBName(db) {
		return "invalid or reserved database name"
	}
	return checkUser(user, host)
}

// NoAutoCreateUser stops a MariaDB GRANT from creating a missing account.
const NoAutoCreateUser = "SET SESSION sql_mode = CONCAT_WS(',', NULLIF(@@sql_mode, ''), 'NO_AUTO_CREATE_USER');\n"

// revoke removes every privilege of the account on db. It is a single
// statement in its own client run, so tolerating ERROR 1141 (no such grant:
// nothing to revoke) cannot hide any other failure, and it never creates an
// account.
func (s *Server) revoke(ctx context.Context, db, user, host string) error {
	return s.execSQL(ctx, "REVOKE ALL PRIVILEGES ON "+grantDB(db)+" FROM "+account(user, host)+";\n", "", "1141")
}

func (s *Server) dbGrantSet(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB(s, raw, func(a DBGrantArgs) string {
		if m := checkGrant(a.DB, a.User, a.Host); m != "" {
			return m
		}
		if _, ok := Privileges[a.Privileges]; !ok {
			return "privileges must be read_only, read_write or all"
		}
		return ""
	})
	if err == nil {
		err = s.owns(a.DB, a.User, a.Host)
	}
	if err != nil {
		return nil, err
	}
	// Revoke, then grant: if the grant fails the account is left with no
	// privileges on db (fail closed).
	if err := s.revoke(ctx, a.DB, a.User, a.Host); err != nil {
		return nil, err
	}
	sql := "GRANT " + Privileges[a.Privileges] + " ON " + grantDB(a.DB) + " TO " + account(a.User, a.Host) + ";\n"
	if s.cfg.DB.Engine == "mariadb" {
		// CONCAT_WS skips the NULL, so an empty sql_mode gets no leading comma.
		sql = NoAutoCreateUser + sql
	}
	return struct{}{}, s.execSQL(ctx, sql, "", "")
}

func (s *Server) dbGrantRevoke(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeDB(s, raw, func(a DBGrantRef) string { return checkGrant(a.DB, a.User, a.Host) })
	if err == nil {
		err = s.owns(a.DB, a.User, a.Host)
	}
	if err != nil {
		return nil, err
	}
	return struct{}{}, s.revoke(ctx, a.DB, a.User, a.Host)
}
