package cli

import (
	"strings"
	"time"

	"meow/internal/core/stack"
	"meow/internal/core/stack/panel"
)

func installCompletion(res stack.InstallResult, plan preparedInstallPlan, panels []panel.InstallResult, duration time.Duration, next, logPath string, dry bool) []string {
	var rows []string
	for _, access := range panels {
		rows = append(rows, "Panel URL", access.URL(), "Retry HTTPS", access.RetryHTTPS(),
			"Panel status", access.Status(), "Automatic renewal", access.RenewalStatus())
	}
	if !dry {
		rows = append(rows, "Web stack", "Installed")
	}
	return append(rows,
		"nginx", res.NginxVersion,
		"Database", plan.databaseLabel(),
		"PHP", strings.Join(res.PHPVersions, ", "),
		"Duration", duration.Round(time.Second).String(),
		"Next", next,
		"Status", "meow status",
		"Log", logPath,
	)
}
