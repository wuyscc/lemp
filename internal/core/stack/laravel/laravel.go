// Package laravel creates Laravel sites via Composer.
package laravel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/composer"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/site"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// Distro is what laravel needs from the distro adapter.
type Distro interface {
	PHPCLI(ver string) string
}

// Manager creates Laravel sites.
type Manager struct {
	Root     string
	Runner   sys.Runner
	UI       *ui.UI
	Prompter *ui.Prompter
	Distro   Distro
	Composer *composer.Manager
	Sites    *site.Manager
	DBEngine string
	WebUser  string // default nginx.WebUser
}

func (m *Manager) webUser() string {
	if m.WebUser != "" {
		return m.WebUser
	}
	return nginx.WebUser
}

func (m *Manager) ui() *ui.UI {
	if m.UI != nil {
		return m.UI
	}
	return ui.New(ui.Options{Runner: m.Runner})
}

// SetEnv sets key=value in a .env file, replacing an existing or commented
// default line if present, or appending otherwise.
func SetEnv(path, key, value string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return sys.WriteFile(path, setEnvLine(raw, key, value), 0o644)
}

func setEnvLine(raw []byte, key, value string) []byte {
	re := regexp.MustCompile(`^#? *` + regexp.QuoteMeta(key) + `=`)
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		lines = nil
	}
	replaced := false
	for i, line := range lines {
		if re.MatchString(line) {
			lines[i] = key + "=" + value
			replaced = true
		}
	}
	if !replaced {
		lines = append(lines, key+"="+value)
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

// maxEnvBytes bounds a .env that the site user could have made huge.
const maxEnvBytes = 1 << 20

// editSiteEnv sets vars in the .env of an isolated site and hands the file
// back to its user. Composer has run the user's code by now, so a link or a
// pipe in its place is refused, never followed.
func (m *Manager) editSiteEnv(ctx context.Context, path, user string, vars [][2]string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() > maxEnvBytes {
		return fmt.Errorf("%s is not a plain file of a sensible size", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxEnvBytes))
	if err != nil {
		return err
	}
	for _, kv := range vars {
		raw = setEnvLine(raw, kv[0], kv[1])
	}
	// A new file renamed into place: nothing at path is written through.
	if err := sys.WriteFile(path, raw, 0o640); err != nil {
		return err
	}
	_, err = m.Runner.Run(ctx, sys.Cmd{Name: "chown", Args: []string{"-h", user + ":" + isolation.WebUser, path}})
	return err
}

// New creates a Laravel site using Composer and configures .env and optional
// scheduler cron.
func (m *Manager) New(ctx context.Context, opts site.AddOptions) (site.AddResult, error) {
	if m.Sites == nil {
		return site.AddResult{}, errors.New("site manager is not configured")
	}
	opts.Type = "laravel"
	opts.AppHook = m.appHook
	return m.Sites.Add(ctx, opts)
}

func (m *Manager) appHook(ctx context.Context, s site.Site) error {
	if m.Composer == nil {
		return errors.New("composer manager is not configured")
	}
	if err := m.Composer.Install(ctx, s.PHP); err != nil {
		return err
	}
	if err := os.Remove(s.DocRoot); err != nil && !os.IsNotExist(err) {
		return err
	}
	u := m.ui()
	u.Info("Creating the Laravel project (this takes a minute)")
	create := []string{"create-project", "laravel/laravel", s.Base, "--no-interaction", "--prefer-dist"}
	if s.User == "" {
		if err := m.Composer.Run(ctx, s.PHP, create...); err != nil {
			return err
		}
	} else {
		paths, err := isolation.PathsFor(m.Sites.State.Root, s.Domain)
		if err != nil {
			return err
		}
		if err := m.Composer.RunAs(ctx, s.PHP, s.User, paths.Tmp, create...); err != nil {
			return err
		}
	}

	envPath := filepath.Join(s.Base, ".env")
	vars := [][2]string{{"APP_URL", "http://" + s.Domain}}
	if s.DBName != "" {
		conn := "mysql"
		if m.DBEngine == "mariadb" {
			conn = "mariadb"
		}
		vars = append(vars, [][2]string{
			{"DB_CONNECTION", conn},
			{"DB_HOST", "127.0.0.1"},
			{"DB_PORT", "3306"},
			{"DB_DATABASE", s.DBName},
			{"DB_USERNAME", s.DBUser},
			{"DB_PASSWORD", s.DBPass},
		}...)
	}
	if s.User == "" {
		for _, kv := range vars {
			if err := SetEnv(envPath, kv[0], kv[1]); err != nil {
				return err
			}
		}
	} else if err := m.editSiteEnv(ctx, envPath, s.User, vars); err != nil {
		return err
	}
	if s.DBName != "" {
		u.OK("Wrote the database settings to %s (run php artisan migrate when ready)", envPath)
	}

	if m.Prompter != nil {
		ok, err := m.Prompter.AskYN("LARAVEL_CRON", "Add the Laravel scheduler to cron?", false)
		if err != nil {
			return err
		}
		if ok {
			cronName := "meow-lemp-" + strings.ReplaceAll(s.Domain, ".", "-")
			cronPath := filepath.Join(m.Root, "etc/cron.d", cronName)
			if err := os.MkdirAll(filepath.Dir(cronPath), 0o755); err != nil {
				return err
			}
			runAs := s.User
			if runAs == "" {
				runAs = m.webUser()
			}
			line := fmt.Sprintf("* * * * * %s cd %s && %s artisan schedule:run >> /dev/null 2>&1\n",
				runAs, s.Base, m.Distro.PHPCLI(s.PHP))
			if err := sys.WriteFile(cronPath, []byte(line), 0o644); err != nil {
				return err
			}
			u.OK("Scheduler cron: %s", cronPath)
		}
	}
	return nil
}
