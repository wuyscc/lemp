// Package fresh decides whether a server is fresh enough for `meow install`
// and whether a later command may run (port of init/lib/fresh.sh).
package stack

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"meow/internal/core/state"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
)

// FreshPackages is what FreshChecker needs from the distro adapter.
type FreshPackages interface {
	PkgInstalled(ctx context.Context, pattern string) bool
}

// FreshChecker inspects the host. Root prefixes filesystem paths (tests); "" = real /.
type FreshChecker struct {
	Distro FreshPackages
	Svc    svc.Manager
	State  state.Store
	Runner sys.Runner
	Root   string
}

// defaultPages are the globs of distro default pages; find -name semantics
// (matched against the base name, a leading dot is not special).
var defaultPages = []string{"index*.html", "404.html", "50x.html", "*.png"}

// Reasons lists why the server is not fresh, in the order bash reports them.
// It stops probing once ctx is done and then returns what it has so far, which
// is incomplete: callers must check ctx.Err() after Reasons (Check does).
func (c FreshChecker) Reasons(ctx context.Context) []string {
	var why []string
	for _, p := range []string{"nginx", "apache2", "httpd", "mariadb*", "mysql*", "percona*", "php*"} {
		if ctx.Err() != nil {
			return why
		}
		if c.Distro.PkgInstalled(ctx, p) {
			why = append(why, "package installed: "+p)
		}
	}
	for _, s := range []string{"nginx", "apache2", "httpd", "mariadb", "mysql", "mysqld", "php-fpm"} {
		if ctx.Err() != nil {
			return why
		}
		if c.Svc.Active(ctx, s) || c.Svc.Enabled(ctx, s) {
			why = append(why, "service active or enabled: "+s)
		}
	}
	// bash pipes ss into awk and ignores ss's own status: a failing or missing
	// ss simply yields no listeners.
	if ctx.Err() != nil {
		return why
	}
	res, _ := c.Runner.Run(ctx, sys.Cmd{Name: "ss", Args: []string{"-ltn"}})
	if ctx.Err() != nil {
		return why
	}
	for _, port := range []int{80, 443} {
		if listening(string(res.Stdout), port) {
			why = append(why, "port "+strconv.Itoa(port)+" is listening")
		}
	}
	root := sys.NewRoot(c.Root)
	for _, d := range []string{"/var/www", "/usr/share/nginx/html"} {
		if hasContent(root.Path(d)) {
			why = append(why, d+" holds site content")
		}
	}
	if exists(c.State.File()) {
		why = append(why, c.State.File()+" exists (meow-lemp already installed)")
	}
	if exists(c.State.EnvFile()) {
		why = append(why, "/etc/lemp/env.json exists")
	}
	return why
}

// Check returns nil on a fresh server, else an error listing every reason.
// A done ctx is an error, never "fresh": the probes fail open when cancelled.
func (c FreshChecker) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("checking the server: %w", err)
	}
	why := c.Reasons(ctx)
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

// listening mirrors awk 'NR>1 && $4 ~ ":port$"'.
func listening(out string, port int) bool {
	suffix := ":" + strconv.Itoa(port)
	for i, line := range strings.Split(out, "\n") {
		if i == 0 {
			continue
		}
		f := strings.Fields(line)
		if len(f) >= 4 && strings.HasSuffix(f[3], suffix) {
			return true
		}
	}
	return false
}

// hasContent mirrors `[[ -d d ]]` plus find d -type f with default pages excluded.
func hasContent(dir string) bool {
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return false
	}
	found := false
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil // find ignores unreadable entries (2>/dev/null)
		}
		if !e.Type().IsRegular() {
			return nil
		}
		for _, g := range defaultPages {
			if ok, _ := path.Match(g, e.Name()); ok {
				return nil
			}
		}
		found = true
		return filepath.SkipAll
	})
	return found
}
