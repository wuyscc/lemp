package db

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"meow/internal/core/sys"
)

// Errors of the management methods. Callers (CLI, helper) map them to their
// own surface; none of them ever carries SQL or client output.

// InvalidError is a rejected argument; nothing ran.
type InvalidError struct{ Msg string }

func (e *InvalidError) Error() string { return e.Msg }

func invalid(msg string) error { return &InvalidError{msg} }

var (
	// ErrNotManaged: the database or account was not created through meow.
	ErrNotManaged = errors.New("object not managed by meow")
	// ErrExists: the server says the database or account already exists.
	ErrExists = errors.New("already exists")
	// ErrNotOnServer: an object to adopt is not on the live server.
	ErrNotOnServer = errors.New("not found on the database server")
)

// ClientError is a failed client run. Num and State are the server's error
// number and SQLSTATE when the client printed them; Err is the transport error.
type ClientError struct {
	Num, State string
	Err        error
}

func (e *ClientError) Error() string {
	if e.Num != "" {
		return fmt.Sprintf("db client failed: ERROR %s (%s)", e.Num, e.State)
	}
	return "db client failed: " + e.Err.Error()
}

func (e *ClientError) Unwrap() error { return e.Err }

// OwnedWriteError: the ownership file could not be read or written.
type OwnedWriteError struct{ Err error }

func (e *OwnedWriteError) Error() string { return "ownership file write failed: " + e.Err.Error() }
func (e *OwnedWriteError) Unwrap() error { return e.Err }

// defaultArgs is the client argv when Server.Args is nil: tab separated
// output without headers, utf8mb4. The client connects as the OS user over
// the local socket.
var defaultArgs = []string{"--batch", "--skip-column-names", "--default-character-set=utf8mb4"}

func (s Server) clientArgs() []string {
	if s.Args != nil {
		return s.Args
	}
	return defaultArgs
}

func (s Server) dry() bool { return s.UI != nil && s.UI.DryRun() }

// query runs script on stdin and returns the client output (stdout+stderr).
func (s Server) query(ctx context.Context, script string) ([]byte, error) {
	res, err := s.Runner.Run(ctx, sys.Cmd{Name: s.Client(), Args: s.clientArgs(), Stdin: strings.NewReader(script)})
	return bytes.Join([][]byte{res.Stdout, res.Stderr}, nil), err
}

// exec runs a mutating script. In dry-run it only previews desc (the script,
// which may hold a password, is never shown). existsErr is the server error
// number meaning "already exists" for this statement; okErr is one that
// counts as success ("" = none). Pass okErr only for a single-statement
// script, so no other statement can be skipped by it.
func (s Server) exec(ctx context.Context, desc, script, existsErr, okErr string) error {
	if s.dry() {
		s.UI.DrySkip(desc)
		return nil
	}
	out, err := s.query(ctx, script)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("db client: %w", ctx.Err())
	}
	m := sqlErr.FindSubmatch(out)
	if m == nil {
		return &ClientError{Err: err}
	}
	switch string(m[1]) {
	case existsErr:
		return ErrExists
	case okErr:
		return nil
	}
	return &ClientError{Num: string(m[1]), State: string(m[2]), Err: err}
}

// owns refuses (before any exec) an object meow did not create.
func (s Server) owns(db, user, host string) error {
	if s.Ledger == nil {
		return ErrNotManaged
	}
	return s.Ledger.Owns(db, user, host)
}

// record applies change to the ledger after the SQL succeeded. If saving
// fails, undoSQL (if any) removes the object just created so nothing unowned
// is left. No ledger means nothing to record; in dry-run nothing happened.
func (s Server) record(ctx context.Context, change func(*Owned), undoSQL string) error {
	if s.Ledger == nil {
		return nil
	}
	if s.dry() {
		a, ok := s.Ledger.(Assumer)
		if !ok { // a persisted Ledger here would silently drop the overlay
			return errors.New("db: dry-run needs a DryLedger")
		}
		a.Assume(change)
		return nil
	}
	err := s.Ledger.Update(change)
	if err == nil {
		return nil
	}
	if undoSQL != "" {
		_ = s.exec(ctx, "", undoSQL, "", "") // best effort; the caller reports the write failure
	}
	return &OwnedWriteError{err}
}

func checkName(name string) error {
	if !ValidName(name) {
		return invalid("invalid or reserved database name")
	}
	return nil
}

func checkUser(user, host string) error {
	switch {
	case !ValidUser(user):
		return invalid("invalid or reserved user name")
	case !ValidHost(host):
		return invalid("host must be an IP address or hostname")
	}
	return nil
}

func checkUserPass(user, host, password string) error {
	if err := checkUser(user, host); err != nil {
		return err
	}
	if !ValidPassword(password) {
		return invalid("password must be 8-128 printable ASCII characters without spaces, quotes or backslashes")
	}
	return nil
}

func checkGrant(db, user, host string) error {
	if err := checkName(db); err != nil {
		return err
	}
	return checkUser(user, host)
}

// CreateDB creates a database and records it as managed.
func (s Server) CreateDB(ctx context.Context, name, charset, collation string) error {
	if err := checkName(name); err != nil {
		return err
	}
	if !ValidCollation(charset, collation) {
		return invalid("unsupported charset or collation")
	}
	sql := fmt.Sprintf("CREATE DATABASE `%s` CHARACTER SET %s COLLATE %s;\n", name, charset, collation)
	if err := s.exec(ctx, "Creating database "+name, sql, "1007", ""); err != nil {
		return err
	}
	return s.record(ctx, func(o *Owned) { o.Add(&o.DBs, name) }, "DROP DATABASE IF EXISTS `"+name+"`;\n")
}

// DropDB drops a managed database.
func (s Server) DropDB(ctx context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	if err := s.owns(name, "", ""); err != nil {
		return err
	}
	if err := s.exec(ctx, "Dropping database "+name, "DROP DATABASE IF EXISTS `"+name+"`;\n", "", ""); err != nil {
		return err
	}
	return s.record(ctx, func(o *Owned) { o.Remove(&o.DBs, name) }, "")
}

// CreateUser creates an account and records it as managed. It has no
// privileges until Grant.
func (s Server) CreateUser(ctx context.Context, user, host, password string) error {
	if err := checkUserPass(user, host, password); err != nil {
		return err
	}
	sql := "CREATE USER " + Account(user, host) + " IDENTIFIED BY '" + password + "';\n"
	if err := s.exec(ctx, "Creating user "+Account(user, host), sql, "1396", ""); err != nil {
		return err
	}
	return s.record(ctx, func(o *Owned) { o.Add(&o.Users, OwnedUser(user, host)) },
		"DROP USER IF EXISTS "+Account(user, host)+";\n")
}

// SetPassword changes the password of a managed account.
func (s Server) SetPassword(ctx context.Context, user, host, password string) error {
	if err := checkUserPass(user, host, password); err != nil {
		return err
	}
	if err := s.owns("", user, host); err != nil {
		return err
	}
	if s.Creds != nil && !s.dry() {
		// The account and its stored password change together, so hold the
		// lock that provisioning and rotation take (re-entered when ctx has it).
		wait := cmp.Or(s.CredsWait, siteCredentialsWait)
		lockCtx, unlock, err := LockSiteCredentialsWithin(ctx, s.Creds.Path, wait)
		if err != nil {
			return err
		}
		defer unlock()
		ctx = lockCtx
	}
	sql := "ALTER USER " + Account(user, host) + " IDENTIFIED BY '" + password + "';\n"
	return s.exec(ctx, "Setting password of "+Account(user, host), sql, "", "")
}

// DropUser drops a managed account.
func (s Server) DropUser(ctx context.Context, user, host string) error {
	if err := checkUser(user, host); err != nil {
		return err
	}
	if err := s.owns("", user, host); err != nil {
		return err
	}
	if err := s.exec(ctx, "Dropping user "+Account(user, host), "DROP USER IF EXISTS "+Account(user, host)+";\n", "", ""); err != nil {
		return err
	}
	return s.record(ctx, func(o *Owned) { o.Remove(&o.Users, OwnedUser(user, host)) }, "")
}

// revokeSQL is the two statements that remove every privilege of the account
// on db: ALL PRIVILEGES does not include GRANT OPTION on either engine, and
// neither accepts both in one statement at database level. Each runs alone in
// its own client run, so tolerating ERROR 1141 (no such grant: nothing to
// revoke; MySQL also says it for a GRANT OPTION the account lacks) cannot
// hide any other failure, and neither ever creates an account.
func revokeSQL(db, user, host string) [2]string {
	on := " ON " + GrantDB(db) + " FROM " + Account(user, host) + ";\n"
	return [2]string{"REVOKE ALL PRIVILEGES" + on, "REVOKE GRANT OPTION" + on}
}

// revokeAll runs revokeSQL.
func (s Server) revokeAll(ctx context.Context, db, user, host string) error {
	for _, sql := range revokeSQL(db, user, host) {
		if err := s.exec(ctx, "Revoking privileges on "+db+" from "+Account(user, host), sql, "", "1141"); err != nil {
			return err
		}
	}
	return nil
}

// Grant replaces the account's privileges on one database with p: revoke,
// then grant, so a failed grant leaves no privileges (fail closed). Both must
// be managed. Never global, never GRANT OPTION.
func (s Server) Grant(ctx context.Context, db, user, host string, p Privileges) error {
	if err := checkGrant(db, user, host); err != nil {
		return err
	}
	privs, err := p.sql()
	if err != nil {
		return err
	}
	if err := s.owns(db, user, host); err != nil {
		return err
	}
	desc := "Granting " + privs + " on " + db + " to " + Account(user, host)
	if err := s.revokeAll(ctx, db, user, host); err != nil {
		return err
	}
	sql := "GRANT " + privs + " ON " + GrantDB(db) + " TO " + Account(user, host) + ";\n"
	if s.Engine == "mariadb" {
		// CONCAT_WS skips the NULL, so an empty sql_mode gets no leading comma.
		sql = NoAutoCreateUser + sql
	}
	return s.exec(ctx, desc, sql, "", "")
}

// Revoke removes all of the account's privileges on one database.
func (s Server) Revoke(ctx context.Context, db, user, host string) error {
	if err := checkGrant(db, user, host); err != nil {
		return err
	}
	if err := s.owns(db, user, host); err != nil {
		return err
	}
	return s.revokeAll(ctx, db, user, host)
}

// Listing is what the live server holds.
type Listing struct {
	Databases []DatabaseInfo
	Users     []UserInfo
	Grants    []GrantInfo
	Owned     Owned
}

// DatabaseInfo is a schema; Managed means meow created it.
type DatabaseInfo struct {
	Name, Charset, Collation string
	Managed                  bool
}

// UserInfo is an account; Managed means meow created it.
type UserInfo struct {
	User, Host string
	Managed    bool
}

// GrantInfo is the set of privileges an account holds on one database.
type GrantInfo struct {
	DB, User, Host string
	Privileges     []string
}

// listSQL reads the live server through information_schema, which both
// engines have and which needs no per-account SHOW GRANTS loop. The first
// column tags the row kind.
const listSQL = "SELECT 'D', schema_name, default_character_set_name, default_collation_name FROM information_schema.schemata ORDER BY schema_name;\n" +
	"SELECT DISTINCT 'U', grantee, '', '' FROM information_schema.user_privileges ORDER BY grantee;\n" +
	"SELECT 'G', grantee, table_schema, privilege_type FROM information_schema.schema_privileges ORDER BY grantee, table_schema, privilege_type;\n"

// List returns the live databases, accounts and per-database grants, flagged
// managed when the ledger knows them. It is read-only, so it also runs in dry-run.
func (s Server) List(ctx context.Context) (Listing, error) {
	out, err := s.query(ctx, listSQL)
	if err != nil {
		if ctx.Err() != nil {
			return Listing{}, fmt.Errorf("db client: %w", ctx.Err())
		}
		if m := sqlErr.FindSubmatch(out); m != nil {
			return Listing{}, &ClientError{Num: string(m[1]), State: string(m[2]), Err: err}
		}
		return Listing{}, &ClientError{Err: err}
	}
	var owned Owned
	if s.Ledger != nil {
		if owned, err = s.Ledger.Snapshot(); err != nil {
			return Listing{}, &OwnedWriteError{err}
		}
	}
	return parseListing(out, owned), nil
}

func parseListing(out []byte, owned Owned) Listing {
	l := Listing{Owned: owned}
	grants := map[string]*GrantInfo{}
	var order []string
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Split(strings.TrimRight(line, "\r"), "\t")
		if len(f) < 4 {
			continue
		}
		for i := range f {
			f[i] = unbatch(f[i])
		}
		switch f[0] {
		case "D":
			l.Databases = append(l.Databases, DatabaseInfo{Name: f[1], Charset: f[2], Collation: f[3], Managed: slices.Contains(owned.DBs, f[1])})
		case "U":
			if u, h, ok := splitGrantee(f[1]); ok {
				l.Users = append(l.Users, UserInfo{User: u, Host: h, Managed: slices.Contains(owned.Users, OwnedUser(u, h))})
			}
		case "G":
			u, h, ok := splitGrantee(f[1])
			if !ok {
				continue
			}
			db := strings.ReplaceAll(f[2], `\_`, "_")
			key := f[1] + "\x00" + db
			g := grants[key]
			if g == nil {
				g = &GrantInfo{DB: db, User: u, Host: h}
				grants[key] = g
				order = append(order, key)
			}
			g.Privileges = append(g.Privileges, f[3])
		}
	}
	for _, k := range order {
		l.Grants = append(l.Grants, *grants[k])
	}
	sort.SliceStable(l.Grants, func(i, j int) bool {
		a, b := l.Grants[i], l.Grants[j]
		return a.User+"@"+a.Host+" "+a.DB < b.User+"@"+b.Host+" "+b.DB
	})
	return l
}

// unbatch undoes the escaping both clients apply to values in --batch mode
// without --raw (\\, \t, \n, \0). A grant's database pattern is stored as
// `shop\_a`, so the client prints `shop\\_a`.
func unbatch(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case '\\':
				b.WriteByte('\\')
				i++
				continue
			case 't':
				b.WriteByte('\t')
				i++
				continue
			case 'n':
				b.WriteByte('\n')
				i++
				continue
			case '0':
				b.WriteByte(0)
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// splitGrantee parses information_schema's 'user'@'host'.
func splitGrantee(g string) (user, host string, ok bool) {
	g = strings.TrimSpace(g)
	i := strings.Index(g, "'@'")
	if len(g) < 5 || g[0] != '\'' || g[len(g)-1] != '\'' || i < 1 {
		return "", "", false
	}
	return g[1:i], g[i+3 : len(g)-1], true
}

// ClientFailure classifies a failed client run from its output: the server's
// "ERROR <n> (<sqlstate>)" when present, else the transport error. The raw
// output is never kept.
func ClientFailure(out []byte, err error) *ClientError {
	if m := sqlErr.FindSubmatch(out); m != nil {
		return &ClientError{Num: string(m[1]), State: string(m[2]), Err: err}
	}
	return &ClientError{Err: err}
}

// AdoptDB registers a database that already exists on the server in the
// ownership ledger, so meow may manage it from now on. The name must pass the
// same validator as CreateDB (no reserved or system names). It is a no-op for
// an already managed database.
func (s Server) AdoptDB(ctx context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	l, err := s.List(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(l.Databases, func(d DatabaseInfo) bool { return d.Name == name }) {
		return ErrNotOnServer
	}
	return s.record(ctx, func(o *Owned) { o.Add(&o.DBs, name) }, "")
}

// AdoptUser registers an existing account in the ownership ledger. Same rules
// as AdoptDB; the host must be one meow manages.
func (s Server) AdoptUser(ctx context.Context, user, host string) error {
	if err := checkUser(user, host); err != nil {
		return err
	}
	l, err := s.List(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(l.Users, func(u UserInfo) bool { return u.User == user && u.Host == host }) {
		return ErrNotOnServer
	}
	return s.record(ctx, func(o *Owned) { o.Add(&o.Users, OwnedUser(user, host)) }, "")
}
