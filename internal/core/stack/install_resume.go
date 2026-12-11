package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"meow/internal/core/state"
)

// InstallInterruptedError reports an install failure with a verified recovery
// checkpoint. Its wrapped error describes what stopped the install.
type InstallInterruptedError struct{ cause error }

func (e *InstallInterruptedError) Error() string { return e.cause.Error() }
func (e *InstallInterruptedError) Unwrap() error { return e.cause }

func (s *Stack) withInstallRecovery(err error) error {
	if err == nil {
		return nil
	}
	if _, _, checkpointErr := s.loadInstallResume(); checkpointErr != nil {
		return err
	}
	return &InstallInterruptedError{cause: err}
}

func (s *Stack) publishInstallEnv(in state.EnvInput, plan InstallPlan, dry bool) error {
	if dry {
		s.Env = &state.Env{
			Family:       in.Family,
			OS:           in.OSID + " " + in.OSVersion,
			NginxConfDir: in.NginxDir,
			WebUser:      in.WebUser,
			PHP:          in.PHP,
			DB:           state.DB{Engine: in.DBEngine, Service: in.DBService},
		}
		return nil
	}
	record, err := json.Marshal(plan)
	if err != nil {
		return fmt.Errorf("encoding the install plan: %w", err)
	}
	if err := s.opts.State.WriteInstallEnv(in, record); err != nil {
		return fmt.Errorf("writing the stack environment: %w", err)
	}
	env, err := s.opts.State.LoadEnv()
	if err != nil {
		return fmt.Errorf("reloading the persisted stack environment: %w", err)
	}
	s.Env = env
	return nil
}

// ResumeInstall finishes an installation that completed the package phase and
// persisted a matching environment. It skips web stack provisioning and may
// install dependencies needed for final Fail2Ban configuration.
func (s *Stack) ResumeInstall(ctx context.Context) (InstallResult, error) {
	return s.ResumeInstallWithProgress(ctx, nil)
}

// ResumeInstallWithProgress reports the remaining milestones after checkpoint verification.
func (s *Stack) ResumeInstallWithProgress(ctx context.Context, report func(InstallProgress)) (_ InstallResult, err error) {
	progress := &installProgress{ui: s.opts.UI, report: report}
	progress.enterPhase(InstallProgress{ID: "resume", Name: "Verifying the recovery checkpoint", Next: "Tune for this server", ReadOnly: true})
	defer func() { progress.finish(err) }()

	dry, err := s.installDryRun()
	if err != nil {
		return InstallResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return InstallResult{}, err
	}
	if !dry {
		lockCtx, unlock, err := s.opts.State.LockInstallResume(ctx)
		if errors.Is(err, os.ErrNotExist) {
			return InstallResult{}, fmt.Errorf("cannot resume the core install: loading the install checkpoint: %w", err)
		}
		if err != nil {
			return InstallResult{}, fmt.Errorf("locking stack installation: %w", err)
		}
		defer unlock()
		ctx = lockCtx
	}
	plan, env, err := s.loadInstallResume()
	if err != nil {
		return InstallResult{}, fmt.Errorf("cannot resume the core install: %w", err)
	}
	s.info("Continuing core setup for PHP %s", strings.Join(plan.PHPVersions, ", "))
	s.info("Tuning and finalizing the existing installation")
	if err := s.InitDB(env); err != nil {
		return InstallResult{}, fmt.Errorf("loading the installed database settings: %w", err)
	}
	s.Env = env
	result, err := s.finishInstall(ctx, plan, dry, progress)
	if !dry {
		err = s.withInstallRecovery(err)
	}
	return result, err
}

func (s *Stack) loadInstallResume() (InstallPlan, *state.Env, error) {
	record, env, err := s.opts.State.LoadInstallCheckpoint()
	if err != nil {
		return InstallPlan{}, nil, fmt.Errorf("loading the install checkpoint: %w", err)
	}
	var plan *InstallPlan
	if err := json.Unmarshal(record, &plan); err != nil {
		return InstallPlan{}, nil, fmt.Errorf("reading the checkpoint install plan: %w", err)
	}
	if plan == nil {
		return InstallPlan{}, nil, fmt.Errorf("the install checkpoint has no install plan")
	}

	if _, err := s.EnsureDistro(); err != nil {
		return InstallPlan{}, nil, fmt.Errorf("detecting the host OS: %w", err)
	}
	if env.Family != s.Info.Family || env.OS != s.Info.ID+" "+s.Info.Version || env.NginxConfDir != s.Layout.Dir {
		return InstallPlan{}, nil, fmt.Errorf("the install checkpoint does not match this host")
	}

	engine := plan.DBEngine
	if engine != "mysql" && engine != "mariadb" {
		engine = ""
	}
	versions := make([]string, 0, len(env.PHP))
	for _, entry := range env.PHP {
		versions = append(versions, entry.Ver)
	}
	if env.DB.Engine != engine || !slices.Equal(versions, plan.PHPVersions) {
		return InstallPlan{}, nil, fmt.Errorf("the install plan does not match the checkpoint environment")
	}
	return *plan, env, nil
}
