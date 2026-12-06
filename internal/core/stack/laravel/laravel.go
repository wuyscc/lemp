// Package laravel creates Laravel sites via Composer.
package laravel

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"meow/internal/core/fsx"
	"meow/internal/core/prompt"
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
	Prompter *prompt.Prompter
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
	out := strings.Join(lines, "\n") + "\n"
	return fsx.WriteFile(path, []byte(out), 0o644)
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
	if err := m.Composer.Run(ctx, s.PHP, "create-project", "laravel/laravel", s.Base, "--no-interaction", "--prefer-dist"); err != nil {
		return err
	}

	envPath := filepath.Join(s.Base, ".env")
	if err := SetEnv(envPath, "APP_URL", "http://"+s.Domain); err != nil {
		return err
	}
	if s.DBName != "" {
		conn := "mysql"
		if m.DBEngine == "mariadb" {
			conn = "mariadb"
		}
		for _, kv := range [][2]string{
			{"DB_CONNECTION", conn},
			{"DB_HOST", "127.0.0.1"},
			{"DB_PORT", "3306"},
			{"DB_DATABASE", s.DBName},
			{"DB_USERNAME", s.DBUser},
			{"DB_PASSWORD", s.DBPass},
		} {
			if err := SetEnv(envPath, kv[0], kv[1]); err != nil {
				return err
			}
		}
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
			line := fmt.Sprintf("* * * * * %s cd %s && %s artisan schedule:run >> /dev/null 2>&1\n",
				m.webUser(), s.Base, m.Distro.PHPCLI(s.PHP))
			if err := fsx.WriteFile(cronPath, []byte(line), 0o644); err != nil {
				return err
			}
			u.OK("Scheduler cron: %s", cronPath)
		}
	}
	return nil
}
