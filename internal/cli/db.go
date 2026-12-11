package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"meow/internal/core/secrets"
	"meow/internal/core/stack/db"
)

const groupDB = "databases"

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

// dbRun opens the cliEnv for one db command, checks that a database engine is
// installed, initializes the DB server + ledger, and calls f.
func dbRun(h Host, f func(e *cliEnv, srv *db.Server, args []string) error) func(*cobra.Command, []string) error {
	return cliRun(h, func(e *cliEnv, args []string) error {
		env, err := e.state.LoadEnv()
		if err != nil {
			return err
		}
		if env.DB.Engine == "" {
			return errors.New("db: no database engine is installed - run 'meow install' first")
		}
		if err := e.stack.InitDB(env); err != nil {
			return err
		}
		e.stack.Env = env
		return f(e, e.stack.DB, args)
	})
}

// readPassword reads one line from stdin. Passwords never travel in argv.
func (e *cliEnv) readPassword() (string, error) {
	line, err := bufio.NewReaderSize(io.LimitReader(e.in, 4096), 4096).ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && line != "") {
		return "", errors.New("--password-stdin: no password on stdin")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// dbPassword returns the password to set: the one on stdin, or a generated one.
func (e *cliEnv) dbPassword(fromStdin bool) (pw string, generated bool, err error) {
	if fromStdin {
		pw, err = e.readPassword()
		return pw, false, err
	}
	pw, err = secrets.RandPass(24)
	return pw, true, err
}

// announceDBPassword stores a generated password in the credentials store and
// prints it once. In dry-run nothing is created, so nothing is stored or printed.
func (e *cliEnv) announceDBPassword(ctx, user, host, pw string) error {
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

func newDBCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "db",
		Short:   "manage databases, users and privileges",
		GroupID: groupDB,
	}
	root.PersistentFlags().Bool("dry-run", false, "show what would run without changing anything")

	list := &cobra.Command{
		Use: "list", Short: "list the databases, users and grants on the server", Args: cobra.NoArgs,
		Long:    "Print every database, user and grant on the server and mark the ones meow created. Run it with sudo.",
		Example: "  meow db list\n  meow db list --json",
	}
	listJSON := list.Flags().Bool("json", false, "output as JSON")
	list.RunE = dbRun(h, func(e *cliEnv, srv *db.Server, _ []string) error { return dbList(e, srv, *listJSON) })
	root.AddCommand(list)

	create := &cobra.Command{
		Use: "create NAME", Short: "create a database", Args: cobra.ExactArgs(1),
		Long: `Create the database NAME with the utf8mb4 character set unless you pass
--charset, and record it as created by meow. Run it with sudo.`,
		Example: "  meow db create shop\n  meow db create legacy --charset latin1",
	}
	charset := create.Flags().String("charset", "utf8mb4", "character set (utf8mb4 or latin1)")
	collation := create.Flags().String("collation", "", "collation (default: the charset's default)")
	create.RunE = dbRun(h, func(e *cliEnv, srv *db.Server, a []string) error {
		coll := *collation
		if coll == "" && len(db.Charsets[*charset]) > 0 {
			coll = db.Charsets[*charset][0]
		}
		if err := srv.CreateDB(e.ctx, a[0], *charset, coll); err != nil {
			return dbMsg("database "+a[0], err)
		}
		fmt.Fprintf(e.out, "created database %s\n", a[0])
		return nil
	})
	root.AddCommand(create)

	root.AddCommand(&cobra.Command{
		Use: "drop NAME", Short: "drop a database created by meow", Args: cobra.ExactArgs(1),
		Long:    "Delete the database NAME and all its data. It refuses databases that meow did not create. Run it with sudo.",
		Example: "  meow db drop shop --dry-run\n  meow db drop shop",
		RunE: dbRun(h, func(e *cliEnv, srv *db.Server, a []string) error {
			if err := srv.DropDB(e.ctx, a[0]); err != nil {
				return dbMsg("database "+a[0], err)
			}
			fmt.Fprintf(e.out, "dropped database %s\n", a[0])
			return nil
		}),
	})

	user := &cobra.Command{Use: "user", Short: "create, change and drop database users"}
	add := &cobra.Command{
		Use:   "add USER",
		Short: "create a database user",
		Long: `Create USER for connections from localhost, or from the host in --host. Its
password is generated, saved in the credentials store and shown once, unless
you pass one with --password-stdin. Pass --db to also grant it access to a
database. Run it with sudo.`,
		Example: `  meow db user add shop --db shop
  meow db user add report --db shop --priv read_only --host 10.0.0.5
  printf '%s\n' "$PW" | meow db user add shop --password-stdin`,
		Args: cobra.ExactArgs(1),
	}
	host := add.Flags().String("host", "localhost", "an IP address or hostname")
	stdinPW := add.Flags().Bool("password-stdin", false, "read the password from stdin instead of generating one")
	onDB := add.Flags().String("db", "", "also grant access to this database")
	priv := add.Flags().String("priv", "read_write", "with --db: read_only, read_write, all or SELECT,INSERT,...")
	add.RunE = dbRun(h, func(e *cliEnv, srv *db.Server, a []string) error {
		var p db.Privileges
		if *onDB != "" {
			var err error
			if p, err = db.ParsePrivileges(*priv); err != nil {
				return dbMsg("", err)
			}
		}
		pw, generated, err := e.dbPassword(*stdinPW)
		if err != nil {
			return err
		}
		if err := srv.CreateUser(e.ctx, a[0], *host, pw); err != nil {
			return dbMsg("user "+a[0]+"@"+*host, err)
		}
		if generated {
			if err := e.announceDBPassword("created user", a[0], *host, pw); err != nil {
				return err
			}
		} else {
			fmt.Fprintf(e.out, "created user %s@%s\n", a[0], *host)
		}
		if *onDB != "" {
			if err := srv.Grant(e.ctx, *onDB, a[0], *host, p); err != nil {
				return dbMsg("database "+*onDB, err)
			}
			fmt.Fprintf(e.out, "granted %s on %s to %s@%s\n", *priv, *onDB, a[0], *host)
		}
		return nil
	})

	passwd := &cobra.Command{
		Use:   "passwd USER",
		Short: "set a new password for a database user",
		Long: `Set a new password for USER. The password is generated, saved in the
credentials store and shown once, unless you pass one with --password-stdin.
It refuses users that meow did not create. Run it with sudo.`,
		Example: `  meow db user passwd shop
  printf '%s\n' "$PW" | meow db user passwd shop --password-stdin`,
		Args: cobra.ExactArgs(1),
	}
	phost := passwd.Flags().String("host", "localhost", "an IP address or hostname")
	pstdin := passwd.Flags().Bool("password-stdin", false, "read the password from stdin instead of generating one")
	passwd.RunE = dbRun(h, func(e *cliEnv, srv *db.Server, a []string) error {
		pw, generated, err := e.dbPassword(*pstdin)
		if err != nil {
			return err
		}
		ctx := e.ctx
		if !e.dry && e.creds != nil {
			// Same lock as site provisioning and secret rotate, so the
			// account and its stored password change together.
			lockCtx, unlock, err := db.LockSiteCredentials(ctx, e.creds.Path)
			if err != nil {
				return err
			}
			defer unlock()
			ctx = lockCtx
		}
		if err := srv.SetPassword(ctx, a[0], *phost, pw); err != nil {
			return dbMsg("user "+a[0]+"@"+*phost, err)
		}
		if generated {
			return e.announceDBPassword("new password for", a[0], *phost, pw)
		}
		fmt.Fprintf(e.out, "password changed for %s@%s\n", a[0], *phost)
		return nil
	})

	udrop := &cobra.Command{
		Use:     "drop USER",
		Short:   "drop a database user created by meow",
		Long:    "Delete USER for localhost, or for the host in --host. It refuses users that meow did not create. Run it with sudo.",
		Example: "  meow db user drop shop\n  meow db user drop report --host 10.0.0.5",
		Args:    cobra.ExactArgs(1),
	}
	dhost := udrop.Flags().String("host", "localhost", "an IP address or hostname")
	udrop.RunE = dbRun(h, func(e *cliEnv, srv *db.Server, a []string) error {
		if err := srv.DropUser(e.ctx, a[0], *dhost); err != nil {
			return dbMsg("user "+a[0]+"@"+*dhost, err)
		}
		fmt.Fprintf(e.out, "dropped user %s@%s\n", a[0], *dhost)
		return nil
	})
	user.AddCommand(add, passwd, udrop)
	root.AddCommand(user)

	grant := &cobra.Command{
		Use:   "grant USER NAME",
		Short: "give a user privileges on one database",
		Long: `Give USER the privileges in --priv on the database NAME: read_only,
read_write, all, or a list such as SELECT,INSERT. It replaces any privileges
USER already has on NAME. Both must have been created by meow. Run it with
sudo.`,
		Example: `  meow db grant shop shop --priv read_write
  meow db grant report shop --priv SELECT --host 10.0.0.5`,
		Args: cobra.ExactArgs(2),
	}
	ghost := grant.Flags().String("host", "localhost", "an IP address or hostname")
	gpriv := grant.Flags().String("priv", "", "read_only, read_write, all or SELECT,INSERT,... (required)")
	grant.RunE = dbRun(h, func(e *cliEnv, srv *db.Server, a []string) error {
		p, err := db.ParsePrivileges(*gpriv)
		if err != nil {
			return dbMsg("", err)
		}
		if err := srv.Grant(e.ctx, a[1], a[0], *ghost, p); err != nil {
			return dbMsg("database "+a[1]+" or user "+a[0]+"@"+*ghost, err)
		}
		fmt.Fprintf(e.out, "granted %s on %s to %s@%s\n", *gpriv, a[1], a[0], *ghost)
		return nil
	})
	revoke := &cobra.Command{
		Use:     "revoke USER NAME",
		Short:   "remove all of a user's privileges on one database",
		Long:    "Remove every privilege USER has on the database NAME; the user itself stays. Both must have been created by meow. Run it with sudo.",
		Example: "  meow db revoke report shop\n  meow db revoke report shop --host 10.0.0.5",
		Args:    cobra.ExactArgs(2),
	}
	rhost := revoke.Flags().String("host", "localhost", "an IP address or hostname")
	revoke.RunE = dbRun(h, func(e *cliEnv, srv *db.Server, a []string) error {
		if err := srv.Revoke(e.ctx, a[1], a[0], *rhost); err != nil {
			return dbMsg("database "+a[1]+" or user "+a[0]+"@"+*rhost, err)
		}
		fmt.Fprintf(e.out, "revoked privileges on %s from %s@%s\n", a[1], a[0], *rhost)
		return nil
	})
	root.AddCommand(grant, revoke)
	return root
}

type dbInfoJSON struct {
	Name      string `json:"name"`
	Charset   string `json:"charset"`
	Collation string `json:"collation"`
	Managed   bool   `json:"managed"`
}

type dbUserJSON struct {
	User    string `json:"user"`
	Host    string `json:"host"`
	Managed bool   `json:"managed"`
}

type dbGrantJSON struct {
	DB         string   `json:"db"`
	User       string   `json:"user"`
	Host       string   `json:"host"`
	Privileges []string `json:"privileges"`
}

type dbListJSON struct {
	Databases []dbInfoJSON  `json:"databases"`
	Users     []dbUserJSON  `json:"users"`
	Grants    []dbGrantJSON `json:"grants"`
}

func dbList(e *cliEnv, srv *db.Server, jsonOut bool) error {
	l, err := srv.List(e.ctx)
	if err != nil {
		return err
	}
	if jsonOut {
		out := dbListJSON{
			Databases: make([]dbInfoJSON, 0, len(l.Databases)),
			Users:     make([]dbUserJSON, 0, len(l.Users)),
			Grants:    make([]dbGrantJSON, 0, len(l.Grants)),
		}
		for _, d := range l.Databases {
			out.Databases = append(out.Databases, dbInfoJSON{
				Name:      d.Name,
				Charset:   d.Charset,
				Collation: d.Collation,
				Managed:   d.Managed,
			})
		}
		for _, u := range l.Users {
			out.Users = append(out.Users, dbUserJSON{
				User:    u.User,
				Host:    u.Host,
				Managed: u.Managed,
			})
		}
		for _, g := range l.Grants {
			privs := g.Privileges
			if privs == nil {
				privs = []string{}
			}
			out.Grants = append(out.Grants, dbGrantJSON{
				DB:         g.DB,
				User:       g.User,
				Host:       g.Host,
				Privileges: privs,
			})
		}
		return writeJSON(e.out, out)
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
