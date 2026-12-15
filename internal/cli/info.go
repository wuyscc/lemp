package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"meow/internal/core/buildinfo"
	"meow/internal/core/packages"
	"meow/internal/core/state"
	"meow/internal/core/update"
	"meow/internal/core/versions"
)

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

type versionRowJSON struct {
	Version  string `json:"version"`
	LTS      bool   `json:"lts"`
	EOL      string `json:"eol,omitempty"`
	Status   string `json:"status"`
	Released string `json:"released,omitempty"`
	Verified bool   `json:"verified"`
}

type productVersionsJSON struct {
	Source string           `json:"source"`
	Rows   []versionRowJSON `json:"rows"`
}

type versionsJSON struct {
	MariaDB productVersionsJSON `json:"mariadb"`
	MySQL   productVersionsJSON `json:"mysql"`
	PHP     productVersionsJSON `json:"php"`
}

func newVersionsCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "versions",
		Short: "list installable database and PHP versions",
		Long: `List the MariaDB, MySQL and PHP versions this server can install, with LTS
and end-of-life status. Results are cached; use --refresh to check the
upstream and vendor repositories again. Run it with sudo.`,
		Example: `  meow versions
  meow versions --refresh
  meow versions --json`,
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
	}
	refresh := cmd.Flags().Bool("refresh", false, "re-probe upstream and vendor repos")
	jsonOut := cmd.Flags().Bool("json", false, "output as JSON")
	cmd.RunE = cliRun(h, func(e *cliEnv, _ []string) error {
		if _, err := e.stack.EnsureDistro(); err != nil {
			return err
		}
		finder := e.stack.VersionsFinder(*refresh)
		if !*jsonOut {
			return finder.Show(e.ctx, e.out)
		}
		today := time.Now()
		loadProduct := func(product string) (productVersionsJSON, error) {
			res, err := finder.Load(e.ctx, product)
			if err != nil {
				return productVersionsJSON{}, err
			}
			rows := make([]versionRowJSON, 0, len(res.Rows))
			for _, r := range res.Rows {
				rows = append(rows, versionRowJSON{
					Version:  r.Version,
					LTS:      r.LTS,
					EOL:      r.EOL,
					Status:   versions.Status(r.EOL, today),
					Released: r.Released,
					Verified: r.Verified,
				})
			}
			return productVersionsJSON{Source: res.Source, Rows: rows}, nil
		}
		mdb, err := loadProduct("mariadb")
		if err != nil {
			return err
		}
		mys, err := loadProduct("mysql")
		if err != nil {
			return err
		}
		phpV, err := loadProduct("php")
		if err != nil {
			return err
		}
		return writeJSON(e.out, versionsJSON{
			MariaDB: mdb,
			MySQL:   mys,
			PHP:     phpV,
		})
	})
	return cmd
}

func newUpdateCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "update",
		Short: "update meow to the latest release",
		Long: `Download the latest meow release, verify its checksum and replace the
installed binaries. Use --check to only see whether an update exists, or
--check-packages to list pending nginx, database and PHP package updates.
Run it with sudo.`,
		Example: `  meow update --check
  meow update
  meow update --file meowlemp-linux-amd64.tar.gz --checksum-file meowlemp-linux-amd64.tar.gz.sha256`,
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
	}
	check := cmd.Flags().Bool("check", false, "only report whether an update is available")
	checkPackages := cmd.Flags().Bool("check-packages", false, "refresh repository metadata and report LEMP package candidates")
	file := cmd.Flags().String("file", "", "install from a local release archive")
	checksumFile := cmd.Flags().String("checksum-file", "", "use a detached SHA-256 sidecar for --file")
	panelAttempt := cmd.Flags().String("panel-attempt", "", "install a release approved by the panel")
	_ = cmd.Flags().MarkHidden("panel-attempt")
	cmd.MarkFlagsMutuallyExclusive("panel-attempt", "file")
	cmd.MarkFlagsMutuallyExclusive("panel-attempt", "check")
	cmd.MarkFlagsMutuallyExclusive("panel-attempt", "check-packages")
	cmd.MarkFlagsMutuallyExclusive("file", "check-packages")
	cmd.MarkFlagsMutuallyExclusive("check", "check-packages")
	cmd.Flags().Bool("dry-run", false, "preview update without replacing the binary")
	yes := cmd.Flags().Bool("yes", false, "update without asking for confirmation (same as MEOW_YES=1)")
	cmd.MarkFlagsMutuallyExclusive("dry-run", "check-packages")
	release := cliRun(h, func(e *cliEnv, _ []string) error {
		out, ok := e.out.(*os.File)
		interactive := ok && term.IsTerminal(out.Fd()) && e.getenv("TERM") != "dumb"
		ctx, stop := signal.NotifyContext(e.ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		e.prompter.Interruptible = true
		if *yes {
			origGetenv := e.prompter.Getenv
			e.prompter.Getenv = func(k string) string {
				if k == "MEOW_YES" {
					return "1"
				}
				return origGetenv(k)
			}
		}
		u := &update.Updater{
			File:                *file,
			ChecksumFile:        *checksumFile,
			HTTP:                e.http,
			UI:                  e.ui,
			Prompter:            e.prompter,
			BaseURL:             e.getenv("MEOW_BASE_URL"),
			Ref:                 e.getenv("MEOW_REF"),
			Arch:                runtime.GOARCH,
			Edition:             e.getenv("MEOW_EDITION"),
			InteractiveDownload: interactive,
			BinDir:              filepath.Join(e.root, "usr/local/bin"),
			CurrentVersion:      buildinfo.Version,
			DryRun:              e.dry,
			Root:                e.root,
			Runner:              e.runner,
		}
		if *panelAttempt != "" {
			return u.RunPanelUpdate(ctx, *panelAttempt)
		}
		return u.Run(ctx, *check)
	})
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if cmd.Flags().Changed("panel-attempt") && *panelAttempt == "" {
			return errors.New("--panel-attempt requires a release attempt ID")
		}
		if cmd.Flags().Changed("file") && *file == "" {
			return errors.New("--file requires a release archive path")
		}
		if cmd.Flags().Changed("checksum-file") && (*file == "" || *checksumFile == "") {
			return errors.New("--checksum-file requires a sidecar path and --file")
		}
		if !*checkPackages {
			return release(cmd, args)
		}
		// Scheduled checks bypass the usual CLI entry migration.
		h := h.withDefaults()
		if h.Geteuid() != 0 {
			return errors.New("run as root")
		}
		if h.Getenv("MEOW_DRY_RUN") == "1" {
			fmt.Fprintln(cmd.OutOrStdout(), "Would refresh repository metadata and check LEMP packages.")
			return nil
		}
		env, err := (state.Store{Root: h.Root}).LoadEnv()
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(cmdCtx(cmd), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		fmt.Fprintln(cmd.OutOrStdout(), "Checking LEMP package updates")
		report, err := (packages.Manager{Root: h.Root, Runner: h.Runner, Env: env, Arch: runtime.GOARCH}).Refresh(ctx, true)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		if len(report.Updates) > 0 {
			fmt.Fprintln(w, "PACKAGE\tINSTALLED\tCANDIDATE")
			for _, row := range report.Updates {
				fmt.Fprintf(w, "%s\t%s\t%s\n", row.Name, row.Installed, row.Candidate)
			}
			if err := w.Flush(); err != nil {
				return err
			}
		} else if report.Error == "" {
			fmt.Fprintln(cmd.OutOrStdout(), "No LEMP package updates available.")
		}
		if report.Stale && !report.CheckedAt.IsZero() {
			fmt.Fprintf(cmd.OutOrStdout(), "Cached result from %s\n", report.CheckedAt.Format(time.RFC3339))
		}
		if report.Error != "" {
			return errors.New(report.Error)
		}
		return nil
	}

	return cmd
}

func newVerifyCmd(h Host) *cobra.Command {
	return &cobra.Command{
		Use:   "verify",
		Short: "check installed meow binaries against release checksums",
		Long: `Download the checksum-verified release that matches this server and compare
its binaries with the installed meow binaries. It changes nothing on the
server; run it with sudo.`,
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
		RunE: cliRun(h, func(e *cliEnv, _ []string) error {
			return update.VerifyBinary(e.ctx, update.VerifyOptions{
				HTTP:    e.http,
				UI:      e.ui,
				BaseURL: e.getenv("MEOW_BASE_URL"),
				Ref:     e.getenv("MEOW_REF"),
				Arch:    runtime.GOARCH,
				BinDir:  filepath.Join(e.root, "usr/local/bin"),
			})
		}),
	}
}

type statusServiceJSON struct {
	Name    string `json:"name"`
	Unit    string `json:"unit"`
	Version string `json:"version,omitempty"`
	Active  bool   `json:"active"`
}

type statusSiteJSON struct {
	Domain string `json:"domain"`
	Type   string `json:"type"`
	PHP    string `json:"php,omitempty"`
	Root   string `json:"root"`
}

type statusJSON struct {
	OS struct {
		ID      string `json:"id"`
		Version string `json:"version"`
		Family  string `json:"family"`
		Arch    string `json:"arch"`
	} `json:"os"`
	Services []statusServiceJSON `json:"services"`
	Sites    []statusSiteJSON    `json:"sites"`
	Extras   struct {
		Certbot    bool   `json:"certbot"`
		PhpMyAdmin bool   `json:"phpmyadmin"`
		Panel      string `json:"panel,omitempty"`
	} `json:"extras"`
}

func newStatusCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "show the OS, services, sites and installed apps",
		Long: `Show the OS, the state and version of each stack service, the managed sites
and which optional apps are installed. It changes nothing; run it with sudo.`,
		Example: `  meow status
  meow status --json`,
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
	}
	jsonOut := cmd.Flags().Bool("json", false, "output as JSON")
	cmd.RunE = cliRun(h, func(e *cliEnv, _ []string) error {
		if *jsonOut {
			return e.runStatusJSON()
		}
		return e.runStatus()
	})
	return cmd
}

func (e *cliEnv) runStatus() error {
	return e.stack.Status(e.ctx)
}

func (e *cliEnv) runStatusJSON() error {
	rep, err := e.stack.CollectStatus(e.ctx)
	if err != nil {
		return err
	}

	var out statusJSON
	out.OS.ID = rep.OS.ID
	out.OS.Version = rep.OS.Version
	out.OS.Family = rep.OS.Family
	out.OS.Arch = rep.OS.Arch

	svcs := rep.Services()
	out.Services = make([]statusServiceJSON, 0, len(svcs))
	for _, svc := range svcs {
		out.Services = append(out.Services, statusServiceJSON{
			Name:    svc.Name,
			Unit:    svc.Unit,
			Version: svc.Version,
			Active:  svc.Active,
		})
	}

	out.Sites = make([]statusSiteJSON, 0, len(rep.Sites))
	for _, s := range rep.Sites {
		out.Sites = append(out.Sites, statusSiteJSON{
			Domain: s.Domain,
			Type:   s.Type,
			PHP:    s.PHP,
			Root:   s.Root,
		})
	}

	out.Extras.Certbot = rep.Certbot
	out.Extras.PhpMyAdmin = rep.PhpMyAdmin
	out.Extras.Panel = rep.PanelDomain

	return writeJSON(e.out, out)
}
