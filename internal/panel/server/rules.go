package server

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/nginx/snippets"
	"meow/internal/panel/api"
	"meow/internal/panel/backups"
	"meow/internal/panel/helper/rpc"
)

// Panel-only validation rules shared between request validators and GET /system/rules.
const monitorPathPattern = `^/[A-Za-z0-9._~%/:@!$&'()*+,;=?-]{0,199}$`

var (
	authPasswordBounds = rpc.Bounds{Min: 8, Max: 72}
	monitorPathRe      = regexp.MustCompile(monitorPathPattern)
)

func validMonitorPath(p string) bool { return monitorPathRe.MatchString(p) }

func newValidator() *api.Validator {
	v := api.NewValidator()

	v.Register("backup_passphrase", func(s string) bool { return s == "" || rpc.ValidBackupPassphrase(s) },
		fmt.Sprintf("must be %d-%d characters without control characters", rpc.MinPassphrase, rpc.MaxPassphrase))
	v.Register("file_path", rpc.ValidFilePath, "must be a relative path without '..', control characters or backslashes")

	ident := fmt.Sprintf("must be 1-%d lowercase letters, digits or '_', start with a letter, and not be a reserved name", db.MaxIdent)
	v.Register("db_name", db.ValidName, ident+" or start with '"+db.ReservedPrefix+"'")
	v.Register("db_user", db.ValidUser, ident)
	v.Register("db_host", db.ValidHost, "must be an IP address or hostname")
	v.Register("db_privileges", func(s string) bool { _, err := db.ParsePrivileges(s); return err == nil },
		"must be read_only, read_write, all, or a comma separated list of allowed privileges")
	v.Register("db_password", db.ValidPassword, fmt.Sprintf("must be %d-%d printable ASCII characters without spaces, quotes or backslashes",
		db.MinPassword, db.MaxPassword))

	v.Register("cron_schedule", rpc.ValidCronSchedule, "must be five numeric cron fields or @hourly, @daily, @weekly, @monthly, @yearly")
	v.Register("cron_script", func(s string) bool { return s == "" || rpc.ValidCronScript(s) },
		"must be a .php path inside the site (letters, digits, '.', '_' and '-' folders, up to 8 levels)")

	v.Register("acme_email", rpc.ValidEmail, "must be a valid email address")

	v.Register("domain", rpc.ValidDomain, fmt.Sprintf("must be a lowercase domain name (at most %d chars)", rpc.MaxDomainLen))
	v.Register("site_user", isolation.ValidUser, "must be 3-32 lowercase letters, digits, '_' or '-', start with a letter, and not be a reserved name")
	v.Register("site_root", rpc.ValidRelDocRoot, "must be a relative path of letters, digits, '.', '_' and '-' segments")
	v.Register("redirect_from", rpc.ValidRedirectFrom, "must be an absolute path like /old-page")
	v.Register("redirect_to", rpc.ValidRedirectTo, "must be an absolute path or an http(s) URL")
	v.Register("monitor_path", validMonitorPath, "must start with / and use URL path characters only (at most 200)")
	v.Register("auth_user", rpc.ValidAuthUser, "must be 1-32 letters, digits, '.', '_' or '-'")
	v.Register("auth_password", func(s string) bool { return authPasswordBounds.Contains(len(s)) },
		fmt.Sprintf("must be %d-%d characters", authPasswordBounds.Min, authPasswordBounds.Max))
	v.Register("pm", func(s string) bool { return slices.Contains(rpc.PMs, s) },
		"must be one of: "+strings.Join(rpc.PMs, ", "))

	v.Register("nginx_name", rpc.ValidNginxName, "must be NAME.conf or snippets/NAME.conf (letters, digits, '.', '_' and '-')")
	v.Register("snippet_name", snippets.ValidName, "must be a snippet name from the catalogue")
	v.Register("php_ext", rpc.ValidPHPExt, "must be 1-64 lowercase letters, digits, '_' or '-' starting with a letter or digit")

	return v
}

type serverSiteRules struct {
	rpc.SiteRules
	MonitorPathPattern string     `json:"monitor_path_pattern"`
	AuthPassword       rpc.Bounds `json:"auth_password"`
}

type serverBackupRules struct {
	rpc.BackupRules
	KeepLast     rpc.Bounds `json:"keep_last"`
	KeepDays     rpc.Bounds `json:"keep_days"`
	MaxDatabases int        `json:"max_databases"`
}

type systemRulesResponse struct {
	Site   serverSiteRules   `json:"site"`
	PHP    rpc.PHPRules      `json:"php"`
	Backup serverBackupRules `json:"backup"`
	Cron   rpc.CronRules     `json:"cron"`
}

func systemRules(c fiber.Ctx) error {
	r := rpc.GetRules()
	maps.Copy(r.Backup.ErrorLabels, backups.CopyErrorLabels())
	return api.OK(c, systemRulesResponse{
		Site: serverSiteRules{
			SiteRules:          r.Site,
			MonitorPathPattern: monitorPathPattern,
			AuthPassword:       authPasswordBounds,
		},
		PHP: r.PHP,
		Backup: serverBackupRules{
			BackupRules:  r.Backup,
			KeepLast:     backups.KeepLastBounds,
			KeepDays:     backups.KeepDaysBounds,
			MaxDatabases: backups.MaxDatabases,
		},
		Cron: r.Cron,
	})
}
