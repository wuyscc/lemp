package stack

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"meow/internal/core/state"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
)

// FreshPackages is what FreshChecker needs from the distro adapter.
type FreshPackages interface {
	InstalledPackages(ctx context.Context) ([]string, error)
}

// FreshChecker inspects the host. Root prefixes filesystem paths (tests); "" = real /.
type FreshChecker struct {
	Distro FreshPackages
	Svc    svc.Manager
	State  state.Store
	Runner sys.Runner
	Root   string
}

// TestFreshInventory pins the inventories used by the standalone shell bootstrap.
var (
	freshPackages = []string{"nginx", "nginx-core", "nginx-full", "nginx-light", "nginx-extras",
		"apache2", "httpd", "caddy", "lighttpd", "openlitespeed", "lsws", "mariadb*", "mysql*", "percona*", "php*"}
	freshWebServices = []string{"nginx", "apache2", "httpd", "caddy", "lighttpd", "lsws", "openlitespeed",
		"mariadb", "mysql", "mysqld", "php-fpm"}
	freshWebPorts = []string{"80", "443"}
	freshWebRoots = []string{"/var/www", "/usr/share/nginx/html"}
)

// reasons stops probing on cancellation. Check reports that cancellation.
func (c FreshChecker) reasons(ctx context.Context) []string {
	var why []string
	packages, err := c.Distro.InstalledPackages(ctx)
	if err != nil {
		why = append(why, "cannot read the installed package database: "+err.Error())
	}
	for _, name := range packages {
		folded := strings.ToLower(name)
		for _, pattern := range freshPackages {
			if matched, _ := filepath.Match(pattern, folded); matched {
				why = append(why, "package installed: "+name)
				break
			}
		}
	}
	for _, s := range freshWebServices {
		if ctx.Err() != nil {
			return why
		}
		if c.Svc.Active(ctx, s) || c.Svc.Enabled(ctx, s) {
			why = append(why, "service active or enabled: "+s)
		}
	}
	if ctx.Err() != nil {
		return why
	}
	root := sys.NewRoot(c.Root)
	ports, err := c.listeningPorts(ctx, root)
	if ctx.Err() != nil {
		return why
	}
	if err != nil {
		why = append(why, "cannot inspect TCP listeners: "+err.Error())
	}
	for _, port := range freshWebPorts {
		if ports[port] {
			why = append(why, "port "+port+" is listening")
		}
	}
	for _, d := range freshWebRoots {
		found, err := hasContent(root.Path(d))
		if err != nil {
			why = append(why, "cannot inspect "+d+": "+err.Error())
		} else if found {
			why = append(why, d+" holds site content")
		}
	}
	if exists(c.State.File()) {
		why = append(why, c.State.File()+" exists (meow-lemp already installed)")
	}
	if exists(c.State.EnvFile()) {
		why = append(why, "/etc/lemp/env.json exists")
	}
	if c.State.HasInstallCheckpoint() {
		why = append(why, "an install checkpoint exists")
	}
	return why
}

// Check returns nil on a fresh server, else an error listing every reason.
func (c FreshChecker) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("checking the server: %w", err)
	}
	if _, err := c.Runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"show", "--property=Version", "--value"}}); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("checking the server: %w", ctx.Err())
		}
		return fmt.Errorf("a running systemd manager is required: %w", err)
	}
	why := c.reasons(ctx)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("checking the server: %w", err)
	}
	if len(why) == 0 {
		return nil
	}
	return errors.New("meow install needs a fresh server. Found:" + "\n    - " + strings.Join(why, "\n    - "))
}

// RequireInstalled is nil when the state file exists.
func (c FreshChecker) RequireInstalled() error {
	if exists(c.State.File()) {
		return nil
	}
	return errors.New("meow has not set up this server yet. Run: meow install")
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func (c FreshChecker) listeningPorts(ctx context.Context, root sys.Root) (map[string]bool, error) {
	ports := make(map[string]bool)
	res, err := c.Runner.Run(ctx, sys.Cmd{Name: "ss", Args: []string{"-ltn"}})
	if err == nil {
		_, rows, _ := strings.Cut(string(res.Stdout), "\n")
		for line := range strings.SplitSeq(rows, "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 4 {
				local := fields[3]
				if i := strings.LastIndexByte(local, ':'); i >= 0 {
					ports[local[i+1:]] = true
				}
			}
		}
		return ports, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	for _, path := range []string{"proc/net/tcp", "proc/net/tcp6"} {
		data, err := root.ReadFile(path)
		if path == "proc/net/tcp6" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return ports, err
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 4 || fields[3] != "0A" {
				continue
			}
			_, hexPort, _ := strings.Cut(fields[1], ":")
			if port, err := strconv.ParseUint(hexPort, 16, 16); err == nil {
				ports[strconv.FormatUint(port, 10)] = true
			}
		}
	}
	return ports, nil
}

// hasContent follows the web root itself, as bootstrap's find -H does.
func hasContent(dir string) (bool, error) {
	info, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.IsDir() {
		return false, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return false, err
	}
	found := false
	err = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() || entry.Type()&fs.ModeSymlink != 0 {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found, err
}
