package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"meow/internal/core/packages"
	"meow/internal/core/stack"
	"meow/internal/core/stack/php"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
	"meow/internal/core/versions"
	"meow/internal/panel/helper/rpc"
)

func (s *Server) newStack(out io.Writer) *stack.Stack {
	runner := s.cfg.Runner
	if runner == nil {
		runner = sys.Exec{}
	}
	u := ui.New(ui.Options{
		Out:    out,
		Err:    out,
		Runner: runner,
		Colour: false,
	})
	return stack.New(stack.Options{
		Root:      s.cfg.Root,
		Runner:    runner,
		UI:        u,
		HTTP:      &http.Client{Timeout: 30 * time.Second},
		State:     s.stateStore(),
		Creds:     s.cfg.CredsStore,
		OwnedFile: s.cfg.OwnedFile,
		Accounts:  s.accounts(),

		LookupHost: s.cfg.LookupHost,
	})
}

func (s *Server) validatePHPExtArgs(a rpc.PHPExtArgs) error {
	if err := s.requirePHP(a.PHP); err != nil {
		return err
	}
	if a.ExactPackage {
		if len(a.Extensions) != 1 || !packages.ValidName(a.Extensions[0]) {
			return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "package", Message: "invalid package name"}
		}
		return nil
	}
	if len(a.Extensions) == 0 {
		return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "extensions", Message: "must not be empty"}
	}
	for _, ext := range a.Extensions {
		if !rpc.ValidPHPExt(ext) {
			return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "extensions", Message: "invalid extension name"}
		}
	}
	return nil
}

func (s *Server) phpExtList(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.PHPExtListArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.requirePHP(a.PHP); err != nil {
		return nil, err
	}
	stk := s.newStack(io.Discard)
	if _, err := stk.EnsureDistro(); err != nil {
		return nil, errf(rpc.CodeExecFailed, err.Error())
	}
	exts, err := stk.PHPInstaller().ListExt(ctx, a.PHP)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errf(rpc.CodeTimeout, ctx.Err().Error())
		}
		return nil, errf(rpc.CodeExecFailed, err.Error())
	}
	return rpc.PHPExtListResult{Extensions: exts}, nil
}

func (s *Server) phpExtAdd(_ context.Context, raw json.RawMessage) (any, error) {
	return s.startPHPExt(raw, rpc.ActionPHPExtAdd, "add")
}

func (s *Server) phpExtRemove(_ context.Context, raw json.RawMessage) (any, error) {
	return s.startPHPExt(raw, rpc.ActionPHPExtRemove, "remove")
}

func (s *Server) startPHPExt(raw json.RawMessage, action, operation string) (any, error) {
	a, err := decodeArgs[rpc.PHPExtArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.validatePHPExtArgs(a); err != nil {
		return nil, err
	}
	id, err := s.tools.Start(
		action, a.PHP+":"+strings.Join(a.Extensions, ","), s.cfg.ToolTimeout, nil,
		func(ctx context.Context, out io.Writer) error {
			return s.runPHPExt(ctx, out, operation, a)
		},
		nil,
	)
	if err != nil {
		return nil, err
	}
	return rpc.ToolRunResult{Job: id}, nil
}

// APT errors may include an authenticated repository or proxy URL.
var packageURLAuth = regexp.MustCompile(`://[^/\s]+@`)

func (s *Server) runPHPExt(ctx context.Context, out io.Writer, operation string, a rpc.PHPExtArgs) error {
	id, err := newJobID()
	if err != nil {
		return err
	}
	unit := "meow-php-ext-" + id + ".service"
	args := []string{
		"--wait", "--pipe", "--collect", "--quiet", "--service-type=exec", "--unit=" + unit,
		fmt.Sprintf("--property=RuntimeMaxSec=%dus", max(1, s.cfg.ToolTimeout.Microseconds())),
		"--property=TimeoutStopSec=10s",
		"/usr/local/bin/meow", "php", "ext", operation, "--php", a.PHP,
	}
	if a.ExactPackage {
		args = append(args, "--package")
	}
	args = append(append(args, "--"), a.Extensions...)
	w := &lineWriter{on: func(line string) {
		fmt.Fprintln(out, packageURLAuth.ReplaceAllString(line, "://***@"))
	}}
	_, err = s.cfg.Runner.Run(ctx, sys.Cmd{Name: "systemd-run", Args: args, Stdout: w, Stderr: w})
	w.Flush()
	if ctx.Err() == nil {
		return err
	}
	// Killing the waiting systemd-run process does not stop its service.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if _, stopErr := s.cfg.Runner.Run(cleanup, sys.Cmd{Name: "systemctl", Args: []string{"stop", unit}}); stopErr != nil {
		return errors.Join(ctx.Err(), fmt.Errorf("stop PHP extension unit: %w", stopErr))
	}
	return ctx.Err()
}

func (s *Server) phpList(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	inventory, err := s.loadPHPInventory()
	if err != nil {
		return nil, err
	}
	stk := s.newStack(io.Discard)
	installed := make(map[string]bool, len(inventory.versions))
	out := make([]rpc.PHPVersionInfo, 0, len(inventory.versions))
	for i, p := range inventory.versions {
		installed[p.Ver] = true
		out = append(out, rpc.PHPVersionInfo{
			Active:     p.FPMService != "" && stk.Svc.Active(ctx, p.FPMService),
			CurrentIni: s.readCurrentIni(ctx, p.FPMBin),
			Version:    p.Ver,
			FPMService: p.FPMService,
			Default:    i == 0,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version > out[j].Version })
	catalog := versions.DefaultPHPCatalog(time.Now())
	avail := make([]string, 0, len(catalog.Entries))
	for _, entry := range catalog.Entries {
		if !installed[entry.Version] {
			avail = append(avail, entry.Version)
		}
	}
	return rpc.PHPListResult{Versions: out, Available: avail}, nil
}

func (s *Server) phpLegacy(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	inventory, err := s.loadPHPInventory()
	if err != nil {
		return nil, err
	}
	stk := s.newStack(io.Discard)
	if _, err := stk.EnsureDistro(); err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	catalog, err := stk.VersionsFinder(false).PHPCatalog(ctx, versions.PHPLegacy)
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	out := make([]rpc.PHPLegacyVersion, 0, len(catalog.Entries))
	for _, row := range catalog.Entries {
		if inventory.has(row.Version) {
			continue
		}
		version := rpc.PHPLegacyVersion{Version: row.Version}
		if _, err := time.Parse(time.DateOnly, row.EOL); err == nil {
			version.EOL = row.EOL
		}
		out = append(out, version)
	}
	return rpc.PHPLegacyResult{Versions: out}, nil
}

func (s *Server) phpInstall(_ context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.PHPInstallArgs](raw)
	if err != nil {
		return nil, err
	}
	if !php.ValidVersion(a.PHP) {
		return nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "php", Message: "expected a version like 8.3"}
	}
	p, err := s.phpInfo(a.PHP)
	if err != nil {
		return nil, err
	}
	if p != nil {
		return nil, errf(rpc.CodeConflict, "PHP "+a.PHP+" is already installed")
	}
	id, err := s.tools.Start(
		rpc.ActionPHPInstall, a.PHP, s.cfg.ToolTimeout, nil,
		func(ctx context.Context, out io.Writer) error {
			stk := s.newStack(out)
			if _, err := stk.LoadAll(); err != nil {
				return err
			}
			return stk.InstallPHP(ctx, a.PHP, stack.PHPInstallOptions{TuneRole: "shared", AllowEOL: a.AllowEOL})
		},
		nil,
	)
	if err != nil {
		return nil, err
	}
	return rpc.ToolRunResult{Job: id}, nil
}

func (s *Server) phpRemove(_ context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.PHPVersionArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.requirePHP(a.PHP); err != nil {
		return nil, err
	}
	id, err := s.tools.Start(
		rpc.ActionPHPRemove, a.PHP, s.cfg.ToolTimeout, nil,
		func(ctx context.Context, out io.Writer) error {
			stk := s.newStack(out)
			if _, err := stk.LoadAll(); err != nil {
				return err
			}
			err := stk.RemovePHP(ctx, a.PHP, a.Force, false)
			var inUse *stack.PHPInUseError
			if errors.As(err, &inUse) {
				return &jobError{error: err, code: rpc.CodePHPInUse}
			}
			return err
		},
		nil,
	)
	if err != nil {
		return nil, err
	}
	return rpc.ToolRunResult{Job: id}, nil
}

func (s *Server) phpDefault(_ context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.PHPVersionArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.requirePHP(a.PHP); err != nil {
		return nil, err
	}
	stk := s.newStack(io.Discard)
	if _, err := stk.LoadEnv(); err != nil {
		return nil, errf(rpc.CodeExecFailed, err.Error())
	}
	if err := stk.SetDefaultPHP(a.PHP); err != nil {
		return nil, errf(rpc.CodeExecFailed, err.Error())
	}
	return struct{}{}, nil
}

var phpIniNumber = regexp.MustCompile(`^-?[0-9]+[KMGkmg]?$`)

func (s *Server) readCurrentIni(ctx context.Context, binary string) map[string]string {
	if binary == "" {
		return nil
	}
	res, err := (helperTxn{s: s}).Run(ctx, sys.Cmd{Name: binary, Args: []string{"-i"}})
	if err != nil {
		return nil
	}
	return parseCurrentIni(string(res.Stdout))
}

func parseCurrentIni(output string) map[string]string {
	values := make(map[string]string)
	for _, line := range strings.Split(output, "\n") {
		key, rest, ok := strings.Cut(line, " => ")
		if !ok {
			continue
		}
		if _, allowed := rpc.IniLimits[key]; !allowed {
			continue
		}
		local, _, _ := strings.Cut(rest, " => ")
		if value := strings.TrimSpace(local); phpIniNumber.MatchString(value) {
			values[key] = value
		}
	}
	return values
}
