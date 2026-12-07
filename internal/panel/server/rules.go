package server

import (
	"maps"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper"
)

type serverSiteRules struct {
	helper.SiteRules
	MonitorPathPattern string        `json:"monitor_path_pattern"`
	AuthPassword       helper.Bounds `json:"auth_password"`
}

type serverBackupRules struct {
	helper.BackupRules
	KeepLast     helper.Bounds `json:"keep_last"`
	KeepDays     helper.Bounds `json:"keep_days"`
	MaxDatabases int           `json:"max_databases"`
}

type systemRulesResponse struct {
	Site   serverSiteRules   `json:"site"`
	PHP    helper.PHPRules   `json:"php"`
	Backup serverBackupRules `json:"backup"`
	Cron   helper.CronRules  `json:"cron"`
}

// Panel-only validation bounds shared between request validators and GET /system/rules.
var (
	authPasswordBounds = helper.Bounds{Min: 8, Max: 72}
	keepLastBounds     = helper.Bounds{Min: 0, Max: 365}
	keepDaysBounds     = helper.Bounds{Min: 0, Max: 3650}
)

const maxBackupDatabases = 20

var panelBackupErrorLabels = map[string]string{
	"interrupted":        "Interrupted by a panel restart",
	"no_key":             "Encryption key unavailable",
	"helper_unavailable": "The privileged helper is unavailable",
}

func systemRules(c fiber.Ctx) error {
	r := helper.GetRules()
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
			KeepLast:     keepLastBounds,
			KeepDays:     keepDaysBounds,
			MaxDatabases: maxBackupDatabases,
		},
		Cron: r.Cron,
	})
}
