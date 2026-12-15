package server

import (
	"maps"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/backups"
	"meow/internal/panel/helper/rpc"
)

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

// Panel-only validation bounds shared between request validators and GET /system/rules.
var authPasswordBounds = rpc.Bounds{Min: 8, Max: 72}

var panelBackupErrorLabels = map[string]string{
	"interrupted":        "Interrupted by a panel restart",
	"no_key":             "Encryption key unavailable",
	"helper_unavailable": "The privileged helper is unavailable",
	"upload_not_started": "The remote upload did not start",
	"upload_unconfirmed": "The remote upload could not be confirmed",
}

func systemRules(c fiber.Ctx) error {
	r := rpc.GetRules()
	maps.Copy(r.Backup.ErrorLabels, panelBackupErrorLabels)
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
