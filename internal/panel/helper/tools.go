package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"meow/internal/core/stack"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/pma"
	"meow/internal/core/stack/site"
	"meow/internal/core/stack/wp"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
	coreupdate "meow/internal/core/update"
	"meow/internal/panel/helper/rpc"
)

// Tools run a fixed allowlist of core operations as in-process background jobs.
// Output is kept in memory only (jobs do not survive a helper restart). One
// job runs at a time.

// toolErr: Field is the validated field name and Message is a fixed reason; it never echoes a value.
func toolErr(field, reason string) error {
	return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: field, Message: reason}
}

// checkTool validates a request against its spec and host state.
func (s *Server) checkTool(a rpc.ToolRunArgs) (rpc.ToolSpec, error) {
	if err := rpc.CheckToolRunArgs(a); err != nil {
		return rpc.ToolSpec{}, err
	}
	sp, _ := rpc.LookupToolSpec(a.Tool)
	if a.PHP != "" {
		if err := s.requirePHP(a.PHP); err != nil {
			return sp, err
		}
	}
	if (a.DB || a.Tool == rpc.ToolWPInstall && (a.DBName != "" || a.DBUser != "")) && s.cfg.DB.Engine == "" {
		return sp, toolErr("db", "no database server is installed")
	}
	return sp, nil
}

// vhostExists: <NginxDir>/<domain>.conf exists (domain is validated).
func (s *Server) vhostExists(domain string) (bool, error) {
	if s.cfg.NginxDir == "" {
		return false, errf(rpc.CodeInvalidArgs, "nginx dir not configured")
	}
	_, err := os.Lstat(filepath.Join(s.cfg.NginxDir, domain+".conf"))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, errf(rpc.CodeIO, err.Error())
}

type credWant struct{ key, label string }

// Close cancels a running tools job and waits a bounded time for it.
// Shutdown calls it; tests call it directly.
func (s *Server) Close() {
	s.tools.Close()
}

func credKeyOf(domain string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, domain)
}

// wantedCreds are the values this tool may have generated into the encrypted
// credentials store, and nothing else.
func wantedCreds(a rpc.ToolRunArgs) []credWant {
	n := credKeyOf(a.Domain)
	db := []credWant{{n + "_db_name", "Database name"}, {n + "_db_user", "Database user"}, {n + "_db_password", "Database password"}}
	switch a.Tool {
	case rpc.ToolWPInstall:
		w := db
		if a.Admin != nil && a.Admin.Password == "" {
			w = append(slices.Clone(db), credWant{"wp_" + n + "_admin_password", "WordPress admin password"})
		}
		return w
	case rpc.ToolLaravelNew:
		if a.DB {
			return db
		}
	case rpc.ToolPMAInstall:
		return []credWant{{"pma_htpasswd_user", "phpMyAdmin login user"}, {"pma_htpasswd_password", "phpMyAdmin login password"}}
	}
	return nil
}

// snapshotCreds records existing values for wanted keys before the job starts,
// so harvest only surfaces credentials created or updated by this job.
func (s *Server) snapshotCreds(credKeys []credWant) map[string]string {
	if s.cfg.CredsStore == nil || len(credKeys) == 0 {
		return nil
	}
	prev := make(map[string]string, len(credKeys))
	for _, w := range credKeys {
		if v, ok, err := s.cfg.CredsStore.Get(w.key); err == nil && ok {
			prev[w.key] = v
		}
	}
	return prev
}

// harvest reads newly generated or updated values from CredsStore (only the
// wanted keys) so they can be shown once.
func (s *Server) harvest(credKeys []credWant, prevCreds map[string]string) []rpc.ToolSecret {
	if s.cfg.CredsStore == nil || len(credKeys) == 0 {
		return nil
	}
	var out []rpc.ToolSecret
	for _, w := range credKeys {
		v, ok, err := s.cfg.CredsStore.Get(w.key)
		if err != nil || !ok || v == "" || len(v) > 256 || !rpc.Printable(v) {
			continue
		}
		if prev, had := prevCreds[w.key]; had && prev == v {
			continue
		}
		out = append(out, rpc.ToolSecret{Label: w.label, Value: v})
	}
	return out
}

func (s *Server) toolsRun(_ context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.ToolRunArgs](raw)
	if err != nil {
		return nil, err
	}
	sp, err := s.checkTool(a)
	if err != nil {
		return nil, err
	}
	switch sp.Domain {
	case "new", "site":
		exists, err := s.vhostExists(a.Domain)
		if err != nil {
			return nil, err
		}
		if sp.Domain == "site" && !exists {
			return nil, errf(rpc.CodeNoSite, "domain has no managed vhost")
		}
		if sp.Domain == "new" && exists {
			return nil, errf(rpc.CodeConflict, "a vhost for this domain already exists")
		}
	}
	credKeys := wantedCreds(a)
	prevCreds := s.snapshotCreds(credKeys)
	var masks []string
	if a.Admin != nil && a.Admin.Password != "" {
		masks = append(masks, a.Admin.Password)
	}
	jobID := ""
	if a.CreationKey != "" {
		jobID = rpc.AppJobID(a.CreationKey)
	}
	id, err := s.tools.startWithID(
		jobID, a.Tool, a.Domain, s.cfg.ToolTimeout, masks,
		func(ctx context.Context, out io.Writer) error { return s.runTool(ctx, a, out) },
		func() []rpc.ToolSecret {
			out := s.harvest(credKeys, prevCreds)
			if a.CreationKey != "" && s.cfg.CredsStore != nil && (a.Tool == rpc.ToolWPInstall || a.Tool == rpc.ToolLaravelNew && a.DB) {
				if p, ok, err := db.ReadSiteCredentials(s.cfg.CredsStore, a.Domain, a.CreationKey); err == nil && ok {
					out = append(out, rpc.ToolSecret{Label: "Database name", Value: p.Name},
						rpc.ToolSecret{Label: "Database user", Value: p.User}, rpc.ToolSecret{Label: "Database password", Value: p.Pass})
				}
			}
			return out
		},
	)
	if err != nil {
		return nil, err
	}
	return rpc.ToolRunResult{Job: id}, nil
}

func (s *Server) runTool(ctx context.Context, a rpc.ToolRunArgs, out io.Writer) error {
	if s.cfg.ToolRunner != nil {
		return s.cfg.ToolRunner(ctx, a, out)
	}
	return s.runCoreTool(ctx, a, out)
}

func (s *Server) runCoreTool(ctx context.Context, a rpc.ToolRunArgs, out io.Writer) error {
	if a.Tool == rpc.ToolVerify {
		runner := s.cfg.Runner
		if runner == nil {
			runner = sys.Exec{}
		}
		return coreupdate.VerifyBinary(ctx, coreupdate.VerifyOptions{
			HTTP: &http.Client{Timeout: 30 * time.Second},
			UI: ui.New(ui.Options{
				Out:    out,
				Err:    out,
				Runner: runner,
				Colour: false,
			}),
			Arch:   runtime.GOARCH,
			BinDir: sys.NewRoot(s.cfg.Root).Path("usr/local/bin"),
		})
	}

	stk := s.newStack(out)

	if a.Tool == rpc.ToolVersions {
		if _, err := stk.EnsureDistro(); err != nil {
			return err
		}
		return stk.VersionsFinder(false).Show(ctx, out)
	}

	if a.Tool == rpc.ToolTuneShow {
		if _, err := stk.LoadEnv(); err != nil {
			return err
		}
		in, plan := stk.TunePlan(stack.TuneOptions{})
		plan.Report(in, out)
		return nil
	}

	if _, err := stk.LoadAll(); err != nil {
		return err
	}

	switch a.Tool {
	case rpc.ToolPHPShow:
		rows, err := stk.PHPShow(a.PHP)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		for _, r := range rows {
			fmt.Fprintf(tw, "%s\t%s\n", r.Key, r.Value)
		}
		return tw.Flush()
	case rpc.ToolPHPSet:
		ver := a.PHP
		if ver == "" {
			ver = stk.DefaultPHP()
		}
		if ver == "" {
			return fmt.Errorf("no PHP version installed")
		}
		return stk.PHPCfg().Set(ctx, ver, a.Settings)
	case rpc.ToolStatus:
		return stk.Status(ctx)
	case rpc.ToolComposerInstall:
		return stk.Composer().Install(ctx, stk.DefaultPHP())
	case rpc.ToolPMAInstall:
		pmaMgr := stk.PMA()
		if pa, ok := s.accounts().(pma.Accounts); ok {
			pmaMgr.Accounts = pa
		}
		return pmaMgr.Install(ctx, a.Domain)
	case rpc.ToolPMARemove:
		pmaMgr := stk.PMA()
		if pa, ok := s.accounts().(pma.Accounts); ok {
			pmaMgr.Accounts = pa
		}
		pmaMgr.ConfirmRemove = true
		return pmaMgr.Remove(ctx)
	case rpc.ToolWPInstall:
		ver := a.PHP
		if ver == "" {
			ver = stk.DefaultPHP()
		}
		wpMgr := stk.WP()
		if a.Admin != nil {
			wpMgr.Admin = &wp.AdminOptions{
				User:     a.Admin.User,
				Email:    a.Admin.Email,
				Password: a.Admin.Password,
				Title:    a.Admin.Title,
			}
		} else {
			wpMgr.SkipCoreInstall = true
		}
		_, err := wpMgr.Install(ctx, site.AddOptions{Domain: a.Domain, PHP: ver, User: a.User, DBNames: db.SiteOptions{Name: a.DBName, User: a.DBUser}, PanelCreationKey: a.CreationKey})
		return err
	case rpc.ToolLaravelNew:
		ver := a.PHP
		if ver == "" {
			ver = stk.DefaultPHP()
		}
		_, err := stk.Laravel().New(ctx, site.AddOptions{Domain: a.Domain, PHP: ver, User: a.User, DB: a.DB, DBNames: db.SiteOptions{Name: a.DBName, User: a.DBUser}, PanelCreationKey: a.CreationKey})
		return err
	default:
		return fmt.Errorf("unknown tool %q", a.Tool)
	}
}

func (s *Server) toolsStatus(_ context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.ToolStatusArgs](raw)
	if err != nil {
		return nil, err
	}
	return s.tools.Status(a.Job, a.Offset)
}

func (s *Server) toolsList(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	return rpc.ToolListResult{Jobs: s.tools.List()}, nil
}
