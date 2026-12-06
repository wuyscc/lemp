package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"meow/internal/core/secrets"
	"meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

const groupDB = "databases"

// dbEnv is what the db commands run against. Tests build one around a fake
// runner and temp files; openDB builds the real one.
type dbEnv struct {
	srv   db.Server
	creds *secrets.Store
	in    io.Reader
	out   io.Writer
	dry   bool
	ctx   context.Context
}

// openDB is the seam between the commands and the machine: it checks root,
// reads env.json for the engine and opens the ownership ledger and the
// credentials store. Replaced in tests.
var openDB = func(cmd *cobra.Command, dry bool) (*dbEnv, error) {
	if os.Geteuid() != 0 {
		return nil, errors.New("db: must run as root")
	}
	env, err := state.Store{}.LoadEnv()
	if err != nil {
		return nil, err
	}
	if env.DB.Engine == "" {
		return nil, errors.New("db: no database engine is installed - run 'meow install' first")
	}
	if !dry { // the ledger directory is root-owned 0755, shared with the panel
		if err := os.MkdirAll(filepath.Dir(db.OwnedFile), 0o755); err != nil {
			return nil, err
		}
	}
	ledger, err := db.NewLedger(db.OwnedFile)
	if err != nil {
		return nil, err
	}
	home := os.Getenv("HOME")
	if home == "" {
		home = "/root"
	}
	dir := filepath.Join(home, ".meow-lemp")
	u := ui.New(ui.Options{Out: cmd.OutOrStdout(), Err: cmd.ErrOrStderr(), Runner: sys.Exec{}, DryRun: dry})
	srv := db.Server{Engine: env.DB.Engine, Service: env.DB.Service, Runner: sys.Exec{}, UI: u, Ledger: ledger}
	if dry { // pretend changes stay in memory, off the persisted ledger
		srv.Ledger = db.NewDryLedger(ledger)
	}
	if env.DB.DefaultsFile != "" { // --defaults-extra-file must come first
		srv.Args = append([]string{"--defaults-extra-file=" + env.DB.DefaultsFile},
			"--batch", "--skip-column-names", "--default-character-set=utf8mb4")
	}
	creds := &secrets.Store{Path: filepath.Join(dir, "credentials.enc"), Sealer: &secrets.Sealer{Path: filepath.Join(dir, "credentials.key")}}
	srv.Creds = creds
	return &dbEnv{srv: srv, creds: creds, in: cmd.InOrStdin(), out: cmd.OutOrStdout(), dry: dry}, nil
}

// dbMsg turns a db module error into the text the operator sees.
func dbMsg(what string, err error) error {
	var inv *db.InvalidError
	switch {
	case errors.As(err, &inv):
		return errors.New(inv.Msg)
	case errors.Is(err, db.ErrNotManaged):
		return fmt.Errorf("%s was not created by meow; refusing to change it", what)
	case errors.Is(err, db.ErrExists):
		return fmt.Errorf("%s already exists", what)
	}
	return err
}

// run opens the environment for one command and calls f.
func dbRun(f func(e *dbEnv, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		dry, _ := cmd.Flags().GetBool("dry-run")
		e, err := openDB(cmd, dry)
		if err != nil {
			return err
		}
		e.ctx = cmd.Context()
		if e.ctx == nil {
			e.ctx = context.Background()
		}
		return f(e, args)
	}
}

// readPassword reads one line from stdin. Passwords never travel in argv.
func (e *dbEnv) readPassword() (string, error) {
	line, err := bufio.NewReaderSize(io.LimitReader(e.in, 4096), 4096).ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && line != "") {
		return "", errors.New("--password-stdin: no password on stdin")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// password returns the password to set: the one on stdin, or a generated one.
func (e *dbEnv) password(fromStdin bool) (pw string, generated bool, err error) {
	if fromStdin {
		pw, err = e.readPassword()
		return pw, false, err
	}
	pw, err = secrets.RandPass(24)
	return pw, true, err
}

// announce stores a generated password in the credentials store and prints
// it once. In dry-run nothing is created, so nothing is stored or printed.
func (e *dbEnv) announce(ctx string, user, host, pw string) error {
	if e.dry {
		return nil
	}
	var saveErr error
	if e.creds != nil {
		for _, kv := range [][2]string{{user + "_db_user", user}, {user + "_db_password", pw}} {
			if err := e.creds.Set(kv[0], kv[1]); err != nil {
				saveErr = fmt.Errorf("saving credential %s: %w", kv[0], err)
				break
			}
		}
	} else {
		saveErr = errors.New("no credentials store")
	}
	fmt.Fprintf(e.out, "%s %s@%s\n  password: %s\n", ctx, user, host, pw)
	if saveErr != nil {
		return fmt.Errorf("%w (the password above was NOT saved; note it now)", saveErr)
	}
	fmt.Fprintf(e.out, "  stored as %s_db_password in the credentials store; shown only once\n", user)
	return nil
}

func newDBCmd() *cobra.Command {
	root := &cobra.Command{
		Use:     "db",
		Short:   "list | create | drop | user | grant | revoke   manage databases and users",
		GroupID: groupDB,
	}
	root.PersistentFlags().Bool("dry-run", false, "show what would run without changing anything")

	root.AddCommand(&cobra.Command{
		Use: "list", Short: "list the databases, users and grants on the server", Args: cobra.NoArgs,
		RunE: dbRun(func(e *dbEnv, _ []string) error { return e.list() }),
	})

	create := &cobra.Command{
		Use: "create NAME", Short: "create a database", Args: cobra.ExactArgs(1),
	}
	charset := create.Flags().String("charset", "utf8mb4", "character set (utf8mb4 or latin1)")
	collation := create.Flags().String("collation", "", "collation (default: the charset's default)")
	create.RunE = dbRun(func(e *dbEnv, a []string) error {
		coll := *collation
		if coll == "" && len(db.Charsets[*charset]) > 0 {
			coll = db.Charsets[*charset][0]
		}
		if err := e.srv.CreateDB(e.ctx, a[0], *charset, coll); err != nil {
			return dbMsg("database "+a[0], err)
		}
		fmt.Fprintf(e.out, "created database %s\n", a[0])
		return nil
	})
	root.AddCommand(create)

	root.AddCommand(&cobra.Command{
		Use: "drop NAME", Short: "drop a database created by meow", Args: cobra.ExactArgs(1),
		RunE: dbRun(func(e *dbEnv, a []string) error {
			if err := e.srv.DropDB(e.ctx, a[0]); err != nil {
				return dbMsg("database "+a[0], err)
			}
			fmt.Fprintf(e.out, "dropped database %s\n", a[0])
			return nil
		}),
	})

	user := &cobra.Command{Use: "user", Short: "add | passwd | drop   manage database users"}
	add := &cobra.Command{Use: "add USER", Short: "create a user (password is generated unless --password-stdin)", Args: cobra.ExactArgs(1)}
	host := add.Flags().String("host", "localhost", "localhost or 127.0.0.1")
	stdinPW := add.Flags().Bool("password-stdin", false, "read the password from stdin instead of generating one")
	onDB := add.Flags().String("db", "", "also grant access to this database")
	priv := add.Flags().String("priv", "read_write", "with --db: read_only, read_write, all or SELECT,INSERT,...")
	add.RunE = dbRun(func(e *dbEnv, a []string) error {
		var p db.Privileges
		if *onDB != "" {
			var err error
			if p, err = db.ParsePrivileges(*priv); err != nil {
				return dbMsg("", err)
			}
		}
		pw, generated, err := e.password(*stdinPW)
		if err != nil {
			return err
		}
		if err := e.srv.CreateUser(e.ctx, a[0], *host, pw); err != nil {
			return dbMsg("user "+a[0]+"@"+*host, err)
		}
		if generated {
			if err := e.announce("created user", a[0], *host, pw); err != nil {
				return err
			}
		} else {
			fmt.Fprintf(e.out, "created user %s@%s\n", a[0], *host)
		}
		if *onDB != "" {
			if err := e.srv.Grant(e.ctx, *onDB, a[0], *host, p); err != nil {
				return dbMsg("database "+*onDB, err)
			}
			fmt.Fprintf(e.out, "granted %s on %s to %s@%s\n", *priv, *onDB, a[0], *host)
		}
		return nil
	})

	passwd := &cobra.Command{Use: "passwd USER", Short: "set a new password (generated unless --password-stdin)", Args: cobra.ExactArgs(1)}
	phost := passwd.Flags().String("host", "localhost", "localhost or 127.0.0.1")
	pstdin := passwd.Flags().Bool("password-stdin", false, "read the password from stdin instead of generating one")
	passwd.RunE = dbRun(func(e *dbEnv, a []string) error {
		pw, generated, err := e.password(*pstdin)
		if err != nil {
			return err
		}
		if err := e.srv.SetPassword(e.ctx, a[0], *phost, pw); err != nil {
			return dbMsg("user "+a[0]+"@"+*phost, err)
		}
		if generated {
			return e.announce("new password for", a[0], *phost, pw)
		}
		fmt.Fprintf(e.out, "password changed for %s@%s\n", a[0], *phost)
		return nil
	})

	udrop := &cobra.Command{Use: "drop USER", Short: "drop a user created by meow", Args: cobra.ExactArgs(1)}
	dhost := udrop.Flags().String("host", "localhost", "localhost or 127.0.0.1")
	udrop.RunE = dbRun(func(e *dbEnv, a []string) error {
		if err := e.srv.DropUser(e.ctx, a[0], *dhost); err != nil {
			return dbMsg("user "+a[0]+"@"+*dhost, err)
		}
		fmt.Fprintf(e.out, "dropped user %s@%s\n", a[0], *dhost)
		return nil
	})
	user.AddCommand(add, passwd, udrop)
	root.AddCommand(user)

	grant := &cobra.Command{Use: "grant USER NAME", Short: "give a user privileges on one database", Args: cobra.ExactArgs(2)}
	ghost := grant.Flags().String("host", "localhost", "localhost or 127.0.0.1")
	gpriv := grant.Flags().String("priv", "", "read_only, read_write, all or SELECT,INSERT,... (required)")
	grant.RunE = dbRun(func(e *dbEnv, a []string) error {
		p, err := db.ParsePrivileges(*gpriv)
		if err != nil {
			return dbMsg("", err)
		}
		if err := e.srv.Grant(e.ctx, a[1], a[0], *ghost, p); err != nil {
			return dbMsg("database "+a[1]+" or user "+a[0]+"@"+*ghost, err)
		}
		fmt.Fprintf(e.out, "granted %s on %s to %s@%s\n", *gpriv, a[1], a[0], *ghost)
		return nil
	})
	revoke := &cobra.Command{Use: "revoke USER NAME", Short: "remove all of a user's privileges on one database", Args: cobra.ExactArgs(2)}
	rhost := revoke.Flags().String("host", "localhost", "localhost or 127.0.0.1")
	revoke.RunE = dbRun(func(e *dbEnv, a []string) error {
		if err := e.srv.Revoke(e.ctx, a[1], a[0], *rhost); err != nil {
			return dbMsg("database "+a[1]+" or user "+a[0]+"@"+*rhost, err)
		}
		fmt.Fprintf(e.out, "revoked privileges on %s from %s@%s\n", a[1], a[0], *rhost)
		return nil
	})
	root.AddCommand(grant, revoke)
	return root
}

func (e *dbEnv) list() error {
	l, err := e.srv.List(e.ctx)
	if err != nil {
		return err
	}
	managed := func(b bool) string {
		if b {
			return "yes"
		}
		return "-"
	}
	w := tabwriter.NewWriter(e.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "DATABASE\tCHARSET\tCOLLATION\tMANAGED")
	for _, d := range l.Databases {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", d.Name, d.Charset, d.Collation, managed(d.Managed))
	}
	fmt.Fprintln(w, "\t\t\t")
	fmt.Fprintln(w, "USER\tHOST\t\tMANAGED")
	for _, u := range l.Users {
		fmt.Fprintf(w, "%s\t%s\t\t%s\n", u.User, u.Host, managed(u.Managed))
	}
	fmt.Fprintln(w, "\t\t\t")
	fmt.Fprintln(w, "GRANT\tON\t\tPRIVILEGES")
	for _, g := range l.Grants {
		fmt.Fprintf(w, "%s@%s\t%s\t\t%s\n", g.User, g.Host, g.DB, strings.Join(g.Privileges, ", "))
	}
	return w.Flush()
}
