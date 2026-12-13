package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"io"
	"log"
	"meow/internal/core/applog"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"meow/internal/core/hostdb"
	"meow/internal/core/secrets"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/panel/auth"
	"meow/internal/panel/backups"
	"meow/internal/panel/dbsocket"
	"meow/internal/panel/helper"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/monitoring"
	"meow/internal/panel/server"
	"meow/internal/panel/store"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	if dir := os.Getenv("LOGS_DIRECTORY"); dir != "" {
		log.SetOutput(io.MultiWriter(os.Stderr, applog.ServiceWriter(dir, os.Args[1])))
	}
	switch os.Args[1] {
	case "serve":
		serve()
	case "state-db":
		serveDatabase()
	case "helper":
		runHelper()
	case "init-admin":
		initAdmin()
	case "setup-admin":
		adminCommand(false)
	case "reset-password":
		adminCommand(true)
	default:
		usage()
	}
}

func usage() {
	log.Fatal("usage: meow-panel serve [-listen addr] [-data dir] [-env file] [-helper-socket path]\n" +
		"       meow-panel helper [-socket path] [-env file] [-group name] [-panel-user name]\n" +
		"       meow-panel init-admin [-data dir] [-user name] [-pass pw]\n" +
		"       meow-panel setup-admin|reset-password [-data dir] [-user name]\n" +
		"       meow-panel state-db (systemd socket activation)")
}

func serve() {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:8443", "listen address")
	data := fs.String("data", "/var/lib/meow-panel", "data directory")
	envPath := fs.String("env", "/etc/lemp/env.json", "path to env.json")
	dbSocket := fs.String("db-socket", dbsocket.Path, "panel database socket")
	helperSock := fs.String("helper-socket", "/run/lemp/helper.sock", "root helper unix socket")
	fs.Parse(os.Args[2:])

	e, err := state.Load(*envPath)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(*data, 0o750); err != nil {
		log.Fatal(err)
	}
	var db *sql.DB
	if *data == "/var/lib/meow-panel" || flagWasSet(fs, "db-socket") {
		db = dbsocket.Open(*dbSocket)
	} else {
		db, err = store.Open(filepath.Join(*data, "panel.db"))
	}
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	a := auth.New(db)
	if exists, err := a.HasUsers(); err != nil {
		log.Fatal(err)
	} else if !exists {
		log.Fatal("panel has no administrator; initialize it with meow panel install")
	}
	h := &rpc.Client{Socket: *helperSock}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop) // a second signal kills the panel at once
	go server.RunRenewer(ctx, h, 24*time.Hour, server.RenewWindow, time.Now)
	sealer := &secrets.Sealer{Path: filepath.Join(*data, "backup.key")}
	bk := backups.NewBackups(db, h, sealer, time.Now)
	go bk.RunScheduler(ctx, time.Minute)
	ntf := monitoring.NewNotifier(db, sealer, time.Now)
	mon := monitoring.NewMonitor(db, h, e, ntf, time.Now)
	go mon.RunScheduler(ctx, 10*time.Second)
	go server.RunAuditPruner(ctx, db, 24*time.Hour, time.Now)
	app := server.New(a, e, db, h, server.WithSealer(sealer), server.WithBackups(bk), server.WithMonitor(mon), server.WithNotifier(ntf), server.WithHTTPSWorker(ctx))
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("panel listening on %s", ln.Addr())
	// SIGTERM ends ctx: the background workers stop and the server drains.
	// The drain stays under the units' TimeoutStopSec.
	if err := server.Serve(ctx, app, ln, panelStopWait); err != nil {
		if ctx.Err() == nil {
			log.Fatal(err)
		}
		log.Printf("panel: %v", err)
	}
	log.Printf("panel stopped")
}

// Stop budgets; both stay under TimeoutStopSec=20 in the unit templates.
const (
	panelStopWait  = 10 * time.Second
	helperStopWait = 15 * time.Second
)

// initAdmin creates the initial panel admin user in panel.db when no users
// exist yet. If -pass is empty, a random password is generated and printed to
// stdout with must_change=true.
func initAdmin() {
	fs := flag.NewFlagSet("init-admin", flag.ExitOnError)
	data := fs.String("data", "/var/lib/meow-panel", "data directory")
	username := fs.String("user", "admin", "admin username")
	password := fs.String("pass", "", "admin password (generated if empty)")
	fs.Parse(os.Args[2:])

	if err := os.MkdirAll(*data, 0o750); err != nil {
		log.Fatal(err)
	}
	db, err := openAdminDB(*data, "", false)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	a := auth.New(db)
	var w io.Writer
	if *password == "" {
		w = os.Stdout
	}
	if err := a.EnsureAdminWith(w, *username, *password, *password == ""); err != nil {
		log.Fatal(err)
	}
}

// runHelper runs the root helper daemon. Only root and the panel user may
// connect; the socket is group-owned by -group with mode 0660.
func runHelper() {
	fs := flag.NewFlagSet("helper", flag.ExitOnError)
	sock := fs.String("socket", "/run/lemp/helper.sock", "unix socket path")
	envPath := fs.String("env", "/etc/lemp/env.json", "path to env.json")
	group := fs.String("group", "lemp", "socket group")
	panelUser := fs.String("panel-user", "lemp", "user the panel runs as")
	fs.Parse(os.Args[2:])

	e, err := state.Load(*envPath)
	if err != nil {
		log.Fatal(err)
	}
	u, err := user.Lookup(*panelUser)
	if err != nil {
		log.Fatal(err)
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		log.Fatal(err)
	}
	g, err := user.LookupGroup(*group)
	if err != nil {
		log.Fatal(err)
	}
	gid, err := strconv.Atoi(g.Gid)
	if err != nil {
		log.Fatal(err)
	}
	cfg := helper.ConfigFor(e)
	cfg.EnvFile = *envPath
	cfg.CredsStore = &secrets.Store{
		Path:   secrets.DefaultStorePath,
		Sealer: &secrets.Sealer{Path: secrets.DefaultKeyPath},
	}
	// Vhosts are written to <nginx_conf_dir>/conf.d, which the installer's nginx.conf includes.

	// The backup dir itself (root-only, 0700) is created by the helper on first use;
	// best-effort here since ProtectSystem=strict may make /var read-only.
	if err := os.MkdirAll(filepath.Dir(cfg.BackupDir), 0o755); err != nil {
		log.Printf("helper: create backup parent dir: %v", err)
	}
	for _, d := range []string{cfg.NginxDir, cfg.HtpasswdDir, cfg.CertDir} {
		if err := helper.EnsureDir(d, 0, 0); err != nil {
			log.Fatal(err)
		}
	}
	web, err := user.Lookup(e.WebUser)
	if err != nil {
		log.Fatal(err)
	}
	if cfg.WebUID, err = strconv.Atoi(web.Uid); err != nil {
		log.Fatal(err)
	}
	if cfg.WebGID, err = strconv.Atoi(web.Gid); err != nil {
		log.Fatal(err)
	}
	cfg.AllowedUIDs = []uint32{0, uint32(uid)}
	cfg.Runner = sys.Exec{}
	s, err := helper.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	l, err := helper.Listen(*sock, gid)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("helper listening on %s", *sock)
	sdNotifyReady()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	served := make(chan error, 1)
	go func() { served <- s.Serve(l) }()
	select {
	case err := <-served:
		log.Fatal(err)
	case <-ctx.Done():
	}
	stop() // a second signal kills the helper at once
	// Stop accepting (this removes the socket), cancel a running tools job
	// and let in-flight requests finish, all within the stop budget.
	log.Printf("helper: stopping")
	sctx, cancel := context.WithTimeout(context.Background(), helperStopWait)
	defer cancel()
	if err := s.Shutdown(sctx); err != nil {
		log.Printf("helper: stopped with requests still running: %v", err)
	}
	log.Printf("helper stopped")
}

// sdNotifyReady signals systemd Type=notify readiness if NOTIFY_SOCKET is set.
func sdNotifyReady() {
	addr := os.Getenv("NOTIFY_SOCKET")
	if addr == "" {
		return
	}
	c, err := net.Dial("unixgram", addr)
	if err != nil {
		log.Printf("helper: sd_notify dial %s: %v", addr, err)
		return
	}
	defer c.Close()
	if _, err := c.Write([]byte("READY=1")); err != nil {
		log.Printf("helper: sd_notify write: %v", err)
	}
}

func flagWasSet(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) { found = found || f.Name == name })
	return found
}

func serveDatabase() {
	if os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) || os.Getenv("LISTEN_FDS") != "1" {
		log.Fatal("the panel database requires the systemd socket")
	}
	f := os.NewFile(3, "meow-db.socket")
	listener, err := net.FileListener(f)
	f.Close()
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()
	if listener.Addr().Network() != "unix" {
		log.Fatal("the panel database requires a Unix socket")
	}
	db, err := hostdb.Open(hostdb.Path, false)
	if err != nil {
		log.Fatal(err)
	}
	if err := errors.Join(hostdb.MigratePanel(context.Background(), db), db.Close()); err != nil {
		log.Fatal(err)
	}
	log.Fatal(dbsocket.Serve(listener, hostdb.Path))
}
