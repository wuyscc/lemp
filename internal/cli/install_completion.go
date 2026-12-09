package cli

import (
	"fmt"
	"strings"
	"time"

	"meow/internal/core/stack"
	"meow/internal/core/stack/panel"
	"meow/internal/core/ui"
)

// showPanelNextSteps keeps the panel's immediate action visible on its own line.
func showPanelNextSteps(u *ui.UI, panels []panel.InstallResult) {
	for _, access := range panels {
		switch {
		case access.URL() != "":
			u.Title("Open the control panel")
			fmt.Fprintln(u.Stdout(), "  "+access.URL())
		case access.RetryHTTPS() != "":
			u.Title("Finish HTTPS before signing in")
			u.Info("Point the panel domain at this server and make port 80 reachable, then run:")
			fmt.Fprintln(u.Stdout(), "  "+access.RetryHTTPS())
		}
	}
}

func installCompletion(res stack.InstallResult, plan preparedInstallPlan, panels []panel.InstallResult, duration time.Duration, next, logPath string, dry bool) []string {
	var rows []string
	for _, access := range panels {
		rows = append(rows, "Panel status", access.Status(), "Automatic renewal", access.RenewalStatus(),
			"Basic Auth credentials", access.BasicAuthCredentialsPath)
		if access.URL() != "" || access.RetryHTTPS() != "" {
			next = ""
		}
	}
	if !dry {
		rows = append(rows, "Web stack", "Installed")
	}
	return append(rows,
		"nginx", res.NginxVersion,
		"Database", plan.databaseLabel(),
		"PHP", strings.Join(res.PHPVersions, ", "),
		"Duration", duration.Round(time.Second).String(),
		"Create your first site", next,
		"Add optional apps", optionalInstallCommand(dry),
		"Status", "meow status",
		"Log", logPath,
	)
}

func optionalInstallCommand(dry bool) string {
	if dry {
		return ""
	}
	return "sudo meow install --extras-only"
}
