package helper

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"meow/internal/core/hostunit"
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

func (s *Server) runPHPExt(ctx context.Context, out io.Writer, operation string, a rpc.PHPExtArgs) error {
	id, err := newJobID()
	if err != nil {
		return err
	}
	unit := "meow-php-ext-" + id + ".service"
	cmd := []string{"/usr/local/bin/meow", "php", "ext", operation, "--php", a.PHP}
	if a.ExactPackage {
		cmd = append(cmd, "--package")
	}
	cmd = append(append(cmd, "--"), a.Extensions...)
	w := hostunit.NewRedactingLineWriter(out)
	_, err = (hostunit.Runner{Sys: s.cfg.Runner}).RunSync(ctx, hostunit.UnitSpec{
		Unit:         unit,
		ServiceType:  "exec",
		RuntimeMax:   max(time.Microsecond, s.cfg.ToolTimeout),
		TimeoutStop:  10 * time.Second,
		StopOnCancel: true,
		Stdout:       w,
		Stderr:       w,
		Command:      cmd,
	})
	w.Flush()
	return err
}

func (s *Server) phpList(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.PHPListArgs](raw)
	if err != nil {
		return nil, err
	}
	if args.Version != "" && (!php.ValidVersion(args.Version) || args.InventoryOnly) {
		return nil, errf(rpc.CodeInvalidArgs, "expected one installed PHP version to observe")
	}
	inventory, err := s.loadPHPInventory()
	if err != nil {
		return nil, err
	}
	services := s.newStack(io.Discard).Svc
	installed := make(map[string]bool, len(inventory.versions))
	out := make([]rpc.PHPVersionInfo, 0, len(inventory.versions))
	for i, p := range inventory.versions {
		installed[p.Ver] = true
		if args.Version != "" && args.Version != p.Ver {
			continue
		}
		info := rpc.PHPVersionInfo{
			Version:    p.Ver,
			FPMService: p.FPMService,
			Default:    i == 0,
		}
		if !args.InventoryOnly {
			info.Active = p.FPMService != "" && services.Active(ctx, p.FPMService)
			info.CurrentIni = s.readCurrentIni(ctx, p.FPMBin)
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version > out[j].Version })
	if args.InventoryOnly || args.Version != "" {
		return rpc.PHPListResult{Versions: out}, nil
	}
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
