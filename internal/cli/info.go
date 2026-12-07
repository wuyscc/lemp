package cli

import (
	"encoding/json"
	"io"
	"path/filepath"
	"runtime"
	"time"

	"github.com/spf13/cobra"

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
		Use:     "versions",
		Short:   "list installable versions with LTS/EOL status",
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
		Use:     "update",
		Short:   "fetch the latest meow-lemp",
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
	}
	check := cmd.Flags().Bool("check", false, "only report whether an update is available")
	cmd.Flags().Bool("dry-run", false, "preview update without replacing the binary")
	cmd.RunE = cliRun(h, func(e *cliEnv, _ []string) error {
		u := &update.Updater{
			HTTP:           e.http,
			UI:             e.ui,
			Prompter:       e.prompter,
			BaseURL:        e.getenv("MEOW_BASE_URL"),
			Ref:            e.getenv("MEOW_REF"),
			Arch:           runtime.GOARCH,
			BinDir:         filepath.Join(e.root, "usr/local/bin"),
			CurrentVersion: Version,
			DryRun:         e.dry,
			Root:           e.root,
			Runner:         e.runner,
		}
		return u.Run(e.ctx, *check)
	})
	return cmd
}

func newVerifyCmd(h Host) *cobra.Command {
	return &cobra.Command{
		Use:     "verify",
		Short:   "check installed meow-lemp binaries against release checksums",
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
		Use:     "status",
		Short:   "OS, services, sites and extras",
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
	if _, err := e.loadInstalled(); err != nil {
		return err
	}
	return e.stack.Status(e.ctx)
}

func (e *cliEnv) runStatusJSON() error {
	if _, err := e.loadInstalled(); err != nil {
		return err
	}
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
