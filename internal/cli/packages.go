package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"meow/internal/core/advisories"
	"meow/internal/core/packages"
	"meow/internal/core/stack"
)

func newPackagesCmd(h Host) *cobra.Command {
	root := &cobra.Command{
		Use:     "packages",
		Short:   "list and apply package upgrades",
		GroupID: groupSetup,
	}

	var listSystem bool
	list := &cobra.Command{
		Use:   "list",
		Short: "list pending package upgrades",
		Long: `List the pending upgrades of the packages meow manages: nginx, the database
server, PHP and the tools meow installs. With --system it lists every
upgradable package on the server. Repository metadata is refreshed first when
the last check is older than a day. Run it with sudo.`,
		Example: `  meow packages list
  meow packages list --system`,
		Args: cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			env, err := e.loadInstalled()
			if err != nil {
				return err
			}
			scope := packagesScope(listSystem)
			m := packages.New(packages.Options{
				Root:           e.root,
				Runner:         e.runner,
				Env:            env,
				AdvisoryClient: e.http,
			})
			var report packages.Status
			if e.dry {
				report, err = m.Cached(scope)
			} else {
				report, err = m.Check(e.ctx, scope, false)
			}
			if err != nil {
				return err
			}
			return printPackageStatus(e.out, scope, report)
		}),
	}
	list.Flags().BoolVar(&listSystem, "system", false, "list every upgradable package, not only the LEMP ones")

	var upgradeSystem, yes bool
	upgrade := &cobra.Command{
		Use:   "upgrade",
		Short: "upgrade the LEMP packages, or every package with --system",
		Long: `Refresh repository metadata and upgrade the pending packages meow manages
(nginx, the database server, PHP and the tools meow installs), then restart the
database and reload nginx and PHP-FPM when their packages changed. With
--system it upgrades every installed package, like apt-get upgrade or dnf
upgrade. It never removes packages and keeps config files you changed. It
waits for no install or meow update: when one is running it stops with exit
status 75. Run it with sudo.`,
		Example: `  meow packages upgrade --dry-run
  meow packages upgrade
  meow packages upgrade --system --yes`,
		Args: cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			// The panel runs this in a host unit whose output is the helper's
			// pipe. When the helper stops following, writes to stdout and
			// stderr must fail quietly (EPIPE) instead of killing meow with
			// SIGPIPE, so the reloads, restart and package check after apt
			// still run. Progress writes never abort a step.
			signal.Ignore(syscall.SIGPIPE)
			if _, err := e.loadInstalled(); err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(e.ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
			defer stop()
			opts := stack.PackageUpgradeOptions{Scope: packagesScope(upgradeSystem)}
			if !yes {
				opts.Confirm = func(pending []packages.Update) (bool, error) {
					return e.prompter.AskYN("PACKAGES_UPGRADE",
						fmt.Sprintf("Upgrade %d %s package(s) now?", len(pending), scopeLabel(opts.Scope)), false)
				}
			}
			_, err := e.stack.UpgradePackages(ctx, opts)
			if errors.Is(err, stack.ErrUpgradeCancelled) {
				fmt.Fprintln(e.out, "Nothing was upgraded.")
				return nil
			}
			if _, busy := errors.AsType[stack.UpgradeInProgressError](err); busy {
				return &exitCodeError{err, stack.ExitInstallBusy}
			}
			return err
		}),
	}
	upgrade.Flags().BoolVar(&upgradeSystem, "system", false, "upgrade every installed package, not only the LEMP ones")
	upgrade.Flags().BoolVar(&yes, "yes", false, "upgrade without asking for confirmation")
	upgrade.Flags().Bool("dry-run", false, "show what would be upgraded without changing anything")

	root.AddCommand(list, upgrade)
	return root
}

func printPackageStatus(out io.Writer, scope packages.Scope, report packages.Status) error {
	if len(report.Updates) == 0 && report.Error == "" {
		fmt.Fprintf(out, "No %s package updates available.\n", scopeLabel(scope))
	}
	if len(report.Updates) > 0 {
		w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "PACKAGE\tINSTALLED\tCANDIDATE")
		for _, row := range report.Updates {
			fmt.Fprintf(w, "%s\t%s\t%s\n", row.Name, row.Installed, row.Candidate)
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	if report.Advisories != nil {
		if err := printAdvisories(out, report.Advisories); err != nil {
			return err
		}
	}
	if report.Stale && !report.CheckedAt.IsZero() {
		fmt.Fprintf(out, "Cached result from %s\n", report.CheckedAt.Format(time.RFC3339))
	}
	if report.Error != "" {
		return errors.New(report.Error)
	}
	return nil
}

func printAdvisories(out io.Writer, adv *advisories.Report) error {
	if len(adv.Findings) > 0 {
		fmt.Fprintln(out, "\nSecurity advisories:")
		w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "COMPONENT\tCVE\tSEVERITY\tSTATUS\tFIXED")
		for _, f := range adv.Findings {
			sev := cmp.Or(f.Severity, "UNKNOWN")
			if f.KEV {
				sev += " (KEV)"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
				cmp.Or(f.Component, f.Package),
				f.ID,
				sev,
				formatAdvisoryStatus(f.Status),
				cmp.Or(f.Fixed, "-"),
			)
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	for _, eol := range adv.EOL {
		fmt.Fprintf(out, "Warning: %s %s reached end-of-life on %s\n", componentLabel(eol.Component), eol.Branch, eol.EOLDate)
	}
	if adv.Error != "" {
		fmt.Fprintf(out, "Advisory feed check failed: %s\n", adv.Error)
	}
	return nil
}

func formatAdvisoryStatus(s advisories.Status) string {
	switch s {
	case advisories.StatusFixAvailable:
		return "fix available"
	case advisories.StatusNoFixYet:
		return "no fix yet"
	case advisories.StatusEOLBranch:
		return "EOL branch"
	default:
		return string(s)
	}
}

func componentLabel(comp string) string {
	switch strings.ToLower(comp) {
	case "php":
		return "PHP"
	case "mariadb":
		return "MariaDB"
	case "mysql":
		return "MySQL"
	case "openssl":
		return "OpenSSL"
	default:
		return comp
	}
}

func packagesScope(system bool) packages.Scope {
	if system {
		return packages.ScopeSystem
	}
	return packages.ScopeLEMP
}

func scopeLabel(scope packages.Scope) string {
	if scope == packages.ScopeSystem {
		return "system"
	}
	return "LEMP"
}

// exitCodeError makes RunWith exit with code instead of 1.
type exitCodeError struct {
	error
	code int
}

func (e *exitCodeError) Unwrap() error { return e.error }
