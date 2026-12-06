package server

import (
	"maps"

	"github.com/gofiber/fiber/v3"

	"meow/internal/api"
	"meow/internal/helper"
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

var panelBackupErrorLabels = map[string]string{
	"interrupted":        "Interrupted by a panel restart",
	"no_key":             "Encryption key unavailable",
	"helper_unavailable": "The privileged helper is unavailable",
}

func getSystemRules() systemRulesResponse {
	r := helper.GetRules()
	labels := maps.Clone(r.Backup.ErrorLabels)
	maps.Copy(labels, panelBackupErrorLabels)
	r.Backup.ErrorLabels = labels
	return systemRulesResponse{
		Site: serverSiteRules{
			SiteRules:          r.Site,
			MonitorPathPattern: monitorPathPattern,
			AuthPassword:       helper.Bounds{Min: 8, Max: 72},
		},
		PHP: r.PHP,
		Backup: serverBackupRules{
			BackupRules:  r.Backup,
			KeepLast:     helper.Bounds{Min: 0, Max: 365},
			KeepDays:     helper.Bounds{Min: 0, Max: 3650},
			MaxDatabases: 20,
		},
		Cron: r.Cron,
	}
}

func systemRules(c fiber.Ctx) error {
	return api.OK(c, getSystemRules())
}
