package helper

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"time"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/site"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/panel/helper/rpc"
)

func (s *Server) siteURLStep(ctx context.Context, a rpc.VhostArgs, prev site.Vhost, entry isolation.Entry, paths isolation.Paths) txn.Step {
	typ := site.TypeFor(a.PHP, prev)
	if a.AppType == "wordpress" || a.AppType == "laravel" {
		typ = a.AppType
	}
	before := site.Origin(a.Domain, prev.SSL, prev.HTTPPort, prev.HTTPSPort)
	if !prev.Meow && a.PreviousAppOrigin != "" {
		before = a.PreviousAppOrigin
	}
	after := site.Origin(a.Domain, a.SSL, a.HTTPPort, a.HTTPSPort)
	if a.PHP == "" || before == after || (typ != "wordpress" && typ != "laravel") {
		return nil
	}
	return func() (func() error, bool, error) {
		failed := errf(rpc.CodeAppURL, "Could not update the "+typ+" site URL. Check the application configuration and try again.")
		d, err := s.newStack(io.Discard).EnsureDistro()
		if err != nil {
			return nil, false, failed
		}
		run := func(ctx context.Context, dir string, args ...string) (sys.Result, error) {
			return s.cfg.Runner.Run(ctx, sys.Cmd{
				Name: d.PHPCLI(a.PHP), Args: args, User: entry.User,
				Dir: dir, Env: sys.UserEnv(entry.User, paths.Tmp),
			})
		}
		rollback := func(f func(context.Context) error) func() error {
			return func() error {
				c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
				defer cancel()
				return f(c)
			}
		}
		if typ == "laravel" {
			change := func(c context.Context, from, to string) (bool, error) {
				result, err := run(c, paths.Code, "-r", laravelURLScript, "--", from, to)
				return strings.TrimSpace(string(result.Stdout)) == "changed", err
			}
			changed, err := change(ctx, before, after)
			var undo func() error
			if changed {
				undo = rollback(func(c context.Context) error {
					_, err := change(c, after, before)
					return err
				})
			}
			if err != nil {
				return undo, changed, failed
			}
			return undo, changed, nil
		}
		doc := filepath.Join(paths.Code, a.Root)
		wp := func(c context.Context, args ...string) (sys.Result, error) {
			bin := sys.NewRoot(s.cfg.Root).Path("/usr/local/bin/wp")
			return run(c, doc, append([]string{bin, "--path=" + doc, "--skip-plugins", "--skip-themes"}, args...)...)
		}
		if result, err := wp(ctx, "core", "is-installed"); err != nil {
			if result.ExitCode == 1 && len(combinedOutput(result)) == 0 {
				return nil, false, nil // The browser installer will use the new origin.
			}
			return nil, false, failed
		}
		var changed []string
		undo := rollback(func(c context.Context) error {
			for _, key := range changed {
				if _, err := wp(c, "option", "update", key, before); err != nil {
					return failed
				}
			}
			return nil
		})
		for _, key := range []string{"home", "siteurl"} {
			cur, err := wp(ctx, "option", "get", key)
			if err != nil {
				return undo, len(changed) > 0, failed
			}
			if strings.TrimSpace(string(cur.Stdout)) != before {
				continue // Preserve values that the site owner manages.
			}
			changed = append(changed, key)
			if _, err := wp(ctx, "option", "update", key, after); err != nil {
				return undo, true, failed
			}
		}
		return undo, len(changed) > 0, nil
	}
}

// Run as the site user. Rewrite only the installer-managed APP_URL, with
// an atomic replacement, and discard Laravel's cached configuration.
const laravelURLScript = `
$file = '.env';
if (!is_file($file) || is_link($file)) exit(1);
$data = file_get_contents($file, false, null, 0, 1048577);
if ($data === false || strlen($data) > 1048576) exit(1);
$pattern = '~^APP_URL=' . preg_quote($argv[1], '~') . '(?=\r?$)~m';
$next = preg_replace($pattern, 'APP_URL=' . $argv[2], $data, -1, $count);
if ($count === 0) exit(0);
$tmp = tempnam('.', '.meow-env-');
if ($tmp === false) exit(1);
if (file_put_contents($tmp, $next) !== strlen($next) ||
    !chmod($tmp, fileperms($file) & 0777) || !rename($tmp, $file)) {
    unlink($tmp);
    exit(1);
}
echo "changed\n";
$cache = 'bootstrap/cache/config.php';
if (is_file($cache) && !unlink($cache)) exit(1);
`
