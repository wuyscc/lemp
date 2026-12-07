// Package db runs the installed database server (port of init/modules/db.sh):
// which client to use, SQL over stdin, provisioning and version checks.
package db

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"meow/internal/core/secrets"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// Server is the installed database server; root uses the local socket.
type Server struct {
	Engine  string // mariadb|mysql
	Service string
	Runner  sys.Runner
	UI      *ui.UI
	Creds   *secrets.Store

	// Management (manage.go). All optional.
	Ledger     Ownership // managed databases/accounts; nil = nothing is managed (mutations of existing objects are refused)
	ClientPath string    // client binary override (the helper pins an absolute path)
	Args       []string  // client argv after the binary; nil = batch output over the local socket
}

// Client is the client binary for the engine.
func (s Server) Client() string {
	if s.ClientPath != "" {
		return s.ClientPath
	}
	if s.Engine == "mariadb" {
		return "mariadb"
	}
	return "mysql"
}

// Run feeds sql to the client over stdin as root. The SQL never appears in
// argv, the command line shown by dry-run, or the log.
func (s Server) Run(ctx context.Context, desc, sql string) error {
	return s.UI.Run(ctx, desc, sys.Cmd{Name: s.Client(), Stdin: strings.NewReader(sql)})
}

// Scalar returns the first value of a query ("" on failure). Never pass
// secrets: the SQL is visible in argv (as bash db_scalar); use Run for
// anything sensitive.
func (s Server) Scalar(ctx context.Context, sql string) string {
	res, err := s.Runner.Run(ctx, sys.Cmd{Name: s.Client(), Args: []string{"-N", "-e", sql}})
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(res.Stdout)), "\n")
	return strings.TrimSpace(first)
}

var (
	versionRE  = regexp.MustCompile(`[0-9]+\.[0-9]+(\.[0-9]+)?`)
	distribRE  = regexp.MustCompile(`Distrib ([0-9]+\.[0-9]+(\.[0-9]+)?)`)
	nonAlnumRE = regexp.MustCompile(`[^a-z0-9]`)
)

// Version is the installed server version, e.g. 11.8.2 ("" if unknown). The
// MariaDB client banner "Ver 15.1 Distrib 11.8.2-MariaDB" names the client
// first, so the Distrib number wins when present.
func (s Server) Version(ctx context.Context) string {
	res, err := s.Runner.Run(ctx, sys.Cmd{Name: s.Client(), Args: []string{"--version"}})
	if err != nil {
		return ""
	}
	out := string(res.Stdout)
	if m := distribRE.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	return versionRE.FindString(out)
}

// Provisioned is a database and user created by Provision.
type Provisioned struct{ Name, User, Pass string }

// Provision creates (idempotently) a database and user named from name with a
// fresh random password and records them in the credentials store. In dry-run
// nothing runs and nothing is saved.
func (s Server) Provision(ctx context.Context, name string) (Provisioned, error) {
	if err := ctx.Err(); err != nil {
		return Provisioned{}, fmt.Errorf("provisioning database for %s: %w", name, err)
	}
	if s.Creds == nil && !s.UI.DryRun() {
		return Provisioned{}, errors.New("provisioning needs a credentials store")
	}
	n := nonAlnumRE.ReplaceAllString(strings.ToLower(name), "_")
	short := n
	if len(short) > MaxIdent {
		short = short[:MaxIdent]
	}
	if (!ValidName(short) || !ValidUser(short)) && strings.Trim(n, "_") != "" {
		short = "db_" + n
		if len(short) > MaxIdent {
			short = short[:MaxIdent]
		}
	}
	if !ValidName(short) || !ValidUser(short) {
		return Provisioned{}, fmt.Errorf("cannot derive a valid database name from %q (got %q)", name, short)
	}
	pass, err := secrets.RandPass(24)
	if err != nil {
		return Provisioned{}, fmt.Errorf("generating the password for %s: %w", short, err)
	}
	p := Provisioned{Name: short, User: short, Pass: pass}
	sql := fmt.Sprintf("CREATE DATABASE IF NOT EXISTS `%[1]s` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;\n"+
		"CREATE USER IF NOT EXISTS '%[2]s'@'localhost' IDENTIFIED BY '%[3]s';\n"+
		"ALTER USER '%[2]s'@'localhost' IDENTIFIED BY '%[3]s';\n"+
		"GRANT ALL PRIVILEGES ON %[4]s TO '%[2]s'@'localhost';\n"+
		"FLUSH PRIVILEGES;\n", p.Name, p.User, p.Pass, GrantDB(p.Name))
	if err := s.Run(ctx, "Creating database "+p.Name+" and user "+p.User, sql); err != nil {
		return Provisioned{}, fmt.Errorf("creating database %s: %w", p.Name, err)
	}
	if s.UI.DryRun() { // nothing was created, so there is nothing to record
		return p, nil
	}
	if s.Ledger != nil {
		if err := s.Ledger.Update(func(o *Owned) {
			o.Add(&o.DBs, p.Name)
			o.Add(&o.Users, OwnedUser(p.User, "localhost"))
		}); err != nil {
			return Provisioned{}, &OwnedWriteError{err}
		}
	}
	for _, kv := range [][2]string{{n + "_db_name", p.Name}, {n + "_db_user", p.User}, {n + "_db_password", p.Pass}} {
		if err := s.Creds.Set(kv[0], kv[1]); err != nil {
			return Provisioned{}, fmt.Errorf("saving credential %s: %w", kv[0], err)
		}
	}
	return p, nil
}

// AssertVersion fails unless the installed engine is the release line want
// (install-time check). Dry-run => nil.
func AssertVersion(ctx context.Context, r sys.Runner, u *ui.UI, engine, want string) error {
	if u.DryRun() { // the engine was only previewed
		return nil
	}
	res, err := r.Run(ctx, sys.Cmd{Name: engine, Args: []string{"--version"}})
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("running %s --version: %w", engine, cerr)
		}
		return errors.New("Cannot run " + engine + " --version.")
	}
	out := strings.TrimRight(string(res.Stdout)+string(res.Stderr), "\n")
	if !regexp.MustCompile(`(^|[^0-9.])` + regexp.QuoteMeta(want) + `\.`).MatchString(out) {
		//lint:ignore ST1005 text matches bash
		return fmt.Errorf("Installed %s is not %s (%s). The official repo was probably not used.", engine, want, out)
	}
	return nil
}
