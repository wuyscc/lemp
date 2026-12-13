package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"meow/internal/core/sys"
)

// Remote access: which network interfaces the database server listens on.
//
// The panel owns one option file per host, next to the tuning file that
// 'meow tune' rewrites but separate from it, so a retune never reopens the
// server. Local only (the default for new installs) binds 127.0.0.1 and, on
// MySQL, turns the X Plugin off (MySQL's X Protocol listens on every
// interface on port 33060 by default). Remote access binds 0.0.0.0 and keeps
// the X Plugin off: the classic protocol on the server's port is all a site
// or a remote client needs.

// Network bind addresses the panel writes.
const (
	LocalBind  = "127.0.0.1"
	RemoteBind = "0.0.0.0"
)

// networkHeader marks the file as the panel's; ReadNetwork reports a file
// without it as edited by hand.
const networkHeader = "# managed by lemp: database network access."

// NetworkFile is the panel-owned network option file for engine on family
// (debian|rhel). It lives in the directory the tuning file uses
// (distro DBConfFile) and sorts after the distro's own files there, so its
// bind-address wins over theirs.
func NetworkFile(family, engine string) string {
	switch {
	case family == "rhel":
		return "/etc/my.cnf.d/zz-lemp-network.cnf"
	case engine == "mariadb":
		return "/etc/mysql/mariadb.conf.d/99-lemp-network.cnf"
	default:
		return "/etc/mysql/mysql.conf.d/zz-lemp-network.cnf"
	}
}

// RenderNetwork is the option file for engine with remote access on or off.
func RenderNetwork(engine string, remote bool) (string, error) {
	if engine != "mariadb" && engine != "mysql" {
		return "", fmt.Errorf("unknown database engine %q", engine)
	}
	bind, what := LocalBind, "local connections only (remote access off)"
	if remote {
		bind, what = RemoteBind, "connections from other hosts allowed (remote access on)"
	}
	var b strings.Builder
	b.WriteString(networkHeader + " " + what + ".\n")
	b.WriteString("# The panel's Remote access switch rewrites this file; 'meow tune' and updates leave it alone.\n")
	b.WriteString("[mysqld]\n")
	b.WriteString("bind-address = " + bind + "\n")
	if engine == "mysql" {
		b.WriteString("mysqlx = OFF\n")
	}
	return b.String(), nil
}

// NetworkSetting is what the option file says.
type NetworkSetting string

const (
	NetworkUnset  NetworkSetting = "unset"  // no file: the engine's and distro's defaults apply
	NetworkLocal  NetworkSetting = "local"  // the panel's file, remote access off
	NetworkRemote NetworkSetting = "remote" // the panel's file, remote access on
	NetworkCustom NetworkSetting = "custom" // a file the panel did not write as it is
)

// ReadNetwork classifies the option file at path (missing = NetworkUnset).
func ReadNetwork(path string) (NetworkSetting, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return NetworkUnset, nil
	}
	if err != nil {
		return NetworkCustom, err
	}
	s := string(b)
	for _, engine := range []string{"mariadb", "mysql"} {
		for _, remote := range []bool{false, true} {
			if want, _ := RenderNetwork(engine, remote); s == want {
				if remote {
					return NetworkRemote, nil
				}
				return NetworkLocal, nil
			}
		}
	}
	return NetworkCustom, nil
}

// NetworkStatus is what the running server reports.
type NetworkStatus struct {
	BindAddress    string // @@bind_address; MariaDB reports "" when unset (every interface)
	Port           int
	SkipNetworking bool
	XPlugin        bool   // MySQL X Plugin active
	XBindAddress   string // @@mysqlx_bind_address when XPlugin
	XPort          int
}

// loopbackOnly reports whether a bind-address value (possibly a comma
// separated list, MariaDB 10.11+) names only loopback addresses.
func loopbackOnly(bind string) bool {
	bind = strings.TrimSpace(bind)
	if bind == "" {
		return false
	}
	for _, a := range strings.Split(bind, ",") {
		switch strings.TrimSpace(a) {
		case "127.0.0.1", "::1", "localhost":
		default:
			return false
		}
	}
	return true
}

// Public reports whether the server accepts TCP connections on an interface
// other than loopback (on its port, or the X Plugin's).
func (n NetworkStatus) Public() bool {
	if n.SkipNetworking {
		return false
	}
	return !loopbackOnly(n.BindAddress) || (n.XPlugin && !loopbackOnly(n.XBindAddress))
}

// Network reads the running server's listening addresses over the client.
func (s Server) Network(ctx context.Context) (NetworkStatus, error) {
	row, err := s.row(ctx, "SELECT IFNULL(@@bind_address,''), @@port, @@skip_networking;\n", 3)
	if err != nil {
		return NetworkStatus{}, err
	}
	var n NetworkStatus
	n.BindAddress = row[0]
	n.Port, _ = strconv.Atoi(row[1])
	n.SkipNetworking = row[2] == "1" || strings.EqualFold(row[2], "ON")
	if s.Engine != "mysql" {
		return n, nil
	}
	row, err = s.row(ctx, "SELECT IFNULL((SELECT PLUGIN_STATUS FROM information_schema.PLUGINS WHERE PLUGIN_NAME='mysqlx'),'NONE');\n", 1)
	if err != nil {
		return NetworkStatus{}, err
	}
	if row[0] != "ACTIVE" {
		return n, nil
	}
	n.XPlugin = true
	row, err = s.row(ctx, "SELECT @@mysqlx_bind_address, @@mysqlx_port;\n", 2)
	if err != nil {
		return NetworkStatus{}, err
	}
	n.XBindAddress = row[0]
	n.XPort, _ = strconv.Atoi(row[1])
	return n, nil
}

// row runs a one-row query and returns its tab separated columns.
func (s Server) row(ctx context.Context, script string, cols int) ([]string, error) {
	res, err := s.Runner.Run(ctx, sys.Cmd{Name: s.Client(), Args: s.clientArgs(), Stdin: strings.NewReader(script)})
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("db client: %w", ctx.Err())
		}
		return nil, ClientFailure(append(res.Stdout, res.Stderr...), err)
	}
	line, _, _ := strings.Cut(strings.TrimRight(string(res.Stdout), "\n"), "\n")
	f := strings.Split(line, "\t")
	if len(f) != cols {
		return nil, &ClientError{Err: fmt.Errorf("unexpected reply with %d columns", len(f))}
	}
	return f, nil
}

// Snapshot is the transaction ApplyNetwork needs; *txn.Txn implements it.
type Snapshot interface {
	Lock(ctx context.Context) (context.Context, func(), error)
	Begin(ctx context.Context, files ...string) error
	Commit(ctx context.Context, restart bool, targets ...string) error
	Rollback() error
}

// notTakenError: the server restarted with the new file but reports another
// bind address (another option file overrides it), or did not come back;
// the previous file was restored and the server restarted with it.
type notTakenError struct {
	Want, Got string // Got is "" when the server could not be asked
	Err       error  // the restart or query failure, if any
	Rollback  error  // restoring the previous file or restarting with it failed
}

func (e *notTakenError) Error() string {
	msg := "the database server did not take the network setting"
	switch {
	case e.Err != nil:
		msg += " (" + e.Err.Error() + ")"
	case e.Got != e.Want:
		msg += fmt.Sprintf(" (bind address %q, wanted %q; another option file may set bind-address)", e.Got, e.Want)
	default:
		msg += " (the X Plugin is still active)"
	}
	msg += "; the previous setting was restored"
	if e.Rollback != nil {
		msg += ", but restoring it failed: " + e.Rollback.Error()
	}
	return msg
}

func (e *notTakenError) Unwrap() error { return e.Err }

// NetworkNotTaken reports whether err is ApplyNetwork's "did not take the
// setting" failure, after which the previous file is back in place.
func NetworkNotTaken(err error) bool {
	var nt *notTakenError
	return errors.As(err, &nt)
}

// RollbackRestartTimeout bounds the restart with the restored file.
const RollbackRestartTimeout = 120 * time.Second

// NetworkChange writes the option file and restarts the server with the
// tuning file's snapshot and rollback pattern.
type NetworkChange struct {
	Path    string // where the file goes (root prefix included)
	Remote  bool
	Txn     Snapshot
	Restart func(context.Context) error // restarts the database service
}

// ApplyNetwork writes c.Path, restarts the server and checks that it reports
// the asked bind address (and, on MySQL, no X Plugin). Anything else restores
// the previous file and restarts the server again, all under the
// configuration lock (the lock tune's database restart takes).
func (s Server) ApplyNetwork(ctx context.Context, c NetworkChange) error {
	body, err := RenderNetwork(s.Engine, c.Remote)
	if err != nil {
		return err
	}
	want := LocalBind
	if c.Remote {
		want = RemoteBind
	}
	ctx, release, err := c.Txn.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	if err := os.MkdirAll(filepath.Dir(c.Path), 0o755); err != nil {
		return fmt.Errorf("database network config: %w", err)
	}
	if err := c.Txn.Begin(ctx, c.Path); err != nil {
		return fmt.Errorf("database network config: snapshot: %w", err)
	}
	if err := sys.WriteFile(c.Path, []byte(body), 0o644); err != nil {
		return fmt.Errorf("database network config: write %s: %w", c.Path, errors.Join(err, c.Txn.Rollback()))
	}
	nt := &notTakenError{Want: want}
	if nt.Err = c.Restart(ctx); nt.Err == nil {
		var n NetworkStatus
		if n, nt.Err = s.Network(ctx); nt.Err == nil {
			nt.Got = n.BindAddress
			if n.BindAddress == want && !n.XPlugin {
				return c.Txn.Commit(ctx, false)
			}
		}
	}
	nt.Rollback = c.Txn.Rollback()
	// The rollback restart outlives a cancelled request, but within a bound:
	// a server that hangs on start must not hold the config lock (and the
	// helper's mutex) forever.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), RollbackRestartTimeout)
	defer cancel()
	if err := c.Restart(rctx); err != nil {
		nt.Rollback = errors.Join(nt.Rollback, fmt.Errorf("restart: %w", err))
	}
	return nt
}
