// Package db runs the installed database server (port of init/modules/db.sh):
// which client to use, SQL over stdin, provisioning and version checks.
package db

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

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
	// CredsWait bounds the wait for the site database lock that SetPassword
	// takes when Creds is set; zero means the default (2m) and a
	// negative value fails fast with the busy error.
	CredsWait time.Duration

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
