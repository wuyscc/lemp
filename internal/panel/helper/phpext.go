package helper

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"meow/internal/core/stack"
	"meow/internal/core/stack/php"
	"meow/internal/core/state"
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
		State:     state.Store{Root: s.cfg.Root},
		Creds:     s.cfg.CredsStore,
		OwnedFile: s.cfg.OwnedFile,
	})
}

func (s *Server) syncPHPs(env *state.Env) {
	if env == nil {
		return
	}
	s.phpMu.Lock()
	defer s.phpMu.Unlock()
	for _, p := range s.php {
		if p.FPMService != "" {
			delete(s.units, p.FPMService)
		}
	}
	m := make(map[string]*state.PHP, len(env.PHP))
	for i := range env.PHP {
		p := env.PHP[i]
		m[p.Ver] = &p
		if p.FPMService != "" {
			s.units[p.FPMService] = true
		}
	}
	s.php = m
	s.cfg.PHP = append([]state.PHP(nil), env.PHP...)
}

func (s *Server) validatePHPExtArgs(a rpc.PHPExtArgs) error {
	if !s.hasPHP(a.PHP) {
		return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "php", Message: "version not installed"}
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
	if !s.hasPHP(a.PHP) {
		return nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "php", Message: "version not installed"}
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
	a, err := decodeArgs[rpc.PHPExtArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.validatePHPExtArgs(a); err != nil {
		return nil, err
	}
	id, err := s.tools.Start(
		rpc.ActionPHPExtAdd, a.PHP+":"+strings.Join(a.Extensions, ","), s.cfg.ToolTimeout, nil,
		func(ctx context.Context, out io.Writer) error {
			stk := s.newStack(out)
			if _, err := stk.EnsureDistro(); err != nil {
				return err
			}
			return stk.PHPInstaller().AddExt(ctx, a.PHP, a.Extensions)
		},
		nil,
	)
	if err != nil {
		return nil, err
	}
	return rpc.ToolRunResult{Job: id}, nil
}

func (s *Server) phpExtRemove(_ context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.PHPExtArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.validatePHPExtArgs(a); err != nil {
		return nil, err
	}
	id, err := s.tools.Start(
		rpc.ActionPHPExtRemove, a.PHP+":"+strings.Join(a.Extensions, ","), s.cfg.ToolTimeout, nil,
		func(ctx context.Context, out io.Writer) error {
			stk := s.newStack(out)
			if _, err := stk.EnsureDistro(); err != nil {
				return err
			}
			return stk.PHPInstaller().RemoveExt(ctx, a.PHP, a.Extensions)
		},
		nil,
	)
	if err != nil {
		return nil, err
	}
	return rpc.ToolRunResult{Job: id}, nil
}

func (s *Server) phpList(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	stk := s.newStack(io.Discard)
	var rows []stack.PHPStatus
	if _, err := stk.LoadEnv(); err == nil {
		rows, _ = stk.ListPHP(ctx)
	} else {
		// Fallback to in-memory config when env.json is absent (e.g. unit tests).
		for i, p := range s.phpVersions() {
			rows = append(rows, stack.PHPStatus{
				PHP:     p,
				Active:  p.FPMService != "" && stk.Svc.Active(ctx, p.FPMService),
				Default: i == 0,
			})
		}
	}
	installed := make(map[string]bool, len(rows))
	out := make([]rpc.PHPVersionInfo, 0, len(rows))
	for _, r := range rows {
		installed[r.Ver] = true
		out = append(out, rpc.PHPVersionInfo{
			CurrentIni: s.readCurrentIni(ctx, r.FPMBin),
			Version:    r.Ver,
			FPMService: r.FPMService,
			Active:     r.Active,
			Default:    r.Default,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version > out[j].Version })
	now := time.Now()
	var avail []string
	for _, r := range versions.FallbackRows("php") {
		if !installed[r.Version] && versions.Status(r.EOL, now) != "EOL" {
			avail = append(avail, r.Version)
		}
	}
	if avail == nil {
		avail = []string{}
	}
	return rpc.PHPListResult{Versions: out, Available: avail}, nil
}

func (s *Server) phpInstall(_ context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.PHPVersionArgs](raw)
	if err != nil {
		return nil, err
	}
	if !php.ValidVersion(a.PHP) {
		return nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "php", Message: "expected a version like 8.3"}
	}
	if s.hasPHP(a.PHP) {
		return nil, errf(rpc.CodeConflict, "PHP "+a.PHP+" is already installed")
	}
	id, err := s.tools.Start(
		rpc.ActionPHPInstall, a.PHP, s.cfg.ToolTimeout, nil,
		func(ctx context.Context, out io.Writer) error {
			stk := s.newStack(out)
			if _, err := stk.LoadAll(); err != nil {
				return err
			}
			if err := stk.InstallPHP(ctx, a.PHP, "shared", false); err != nil {
				return err
			}
			s.syncPHPs(stk.Env)
			return nil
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
	if !s.hasPHP(a.PHP) {
		return nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "php", Message: "version not installed"}
	}
	id, err := s.tools.Start(
		rpc.ActionPHPRemove, a.PHP, s.cfg.ToolTimeout, nil,
		func(ctx context.Context, out io.Writer) error {
			stk := s.newStack(out)
			if _, err := stk.LoadAll(); err != nil {
				return err
			}
			if err := stk.RemovePHP(ctx, a.PHP, a.Force, false); err != nil {
				return err
			}
			s.syncPHPs(stk.Env)
			return nil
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
	if !s.hasPHP(a.PHP) {
		return nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "php", Message: "version not installed"}
	}
	stk := s.newStack(io.Discard)
	if _, err := stk.LoadEnv(); err != nil {
		return nil, errf(rpc.CodeExecFailed, err.Error())
	}
	if err := stk.SetDefaultPHP(a.PHP); err != nil {
		return nil, errf(rpc.CodeExecFailed, err.Error())
	}
	s.syncPHPs(stk.Env)
	return struct{}{}, nil
}

var phpIniNumber = regexp.MustCompile(`^-?[0-9]+[KMGkmg]?$`)

func (s *Server) readCurrentIni(ctx context.Context, binary string) map[string]string {
	if binary == "" {
		return nil
	}
	res, err := (helperTxn{s}).Run(ctx, sys.Cmd{Name: binary, Args: []string{"-i"}})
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
