package cli

import (
	"context"
	"errors"
	"strings"

	"meow/internal/core/stack"
	"meow/internal/core/ui"
)

// installRunStatus records the core milestones and latest activity for recovery.
type installRunStatus struct {
	completed    []string
	current      stack.InstallProgress
	stopped      stack.InstallProgress
	mayBePartial bool
}

func (s *installRunStatus) observe(event stack.InstallProgress) {
	switch event.State {
	case stack.InstallRunning:
		s.current = event
		if !event.ReadOnly {
			s.mayBePartial = true
		}
	case stack.InstallDone, stack.InstallSkipped:
		if event.State == stack.InstallDone && !strings.HasPrefix(event.ID, "extra:") {
			s.completed = append(s.completed, event.Name)
		}
		if s.current.ID == event.ID {
			s.current = stack.InstallProgress{}
		}
	case stack.InstallFailed, stack.InstallStopped:
		if s.current.ID == event.ID {
			event.Detail = s.current.Detail
		}
		s.stopped = event
	}
}

func (s installRunStatus) show(u *ui.UI, run installProgressResult, dry bool) {
	completed := strings.Join(s.completed, ", ")
	if completed == "" {
		completed = "No install milestones completed"
	}
	if run.coreComplete && !dry {
		completed = "Core stack installed"
		if len(run.extras.completed) > 0 {
			completed += ", " + strings.Join(run.extras.completed, ", ")
		}
	}
	stopped := s.stopped
	if stopped.Name == "" {
		stopped = s.current
	}
	pending := run.extras.pending
	var interrupted *stack.InstallInterruptedError
	var failedExtra *installExtraFailure
	stoppedAt := stopped.Name
	if stopped.Detail != "" {
		stoppedAt += " (" + stopped.Detail + ")"
	}
	var next string
	switch {
	case errors.As(run.err, &interrupted):
		next = "sudo meow install --resume"
	case dry:
		next = "Review the error, then try the preview again."
	case errors.As(run.err, &failedExtra):
		if stoppedAt == "" {
			stoppedAt = "Installing " + stack.ExtraLabel(failedExtra.name)
		}
		if run.extras.resumable {
			next = "Fix the reported issue, then run sudo meow install --resume"
			break
		}
		assignments := "MEOW_EXTRAS=" + failedExtra.name
		if failedExtra.domain != "" {
			assignments += " MEOW_" + strings.ToUpper(failedExtra.name) + "_DOMAIN=" + failedExtra.domain
		}
		next = "sudo env " + assignments + " meow install --extras-only"
	case run.coreComplete && len(pending) > 0 && run.extras.resumable:
		next = "sudo meow install --resume"
	case run.coreComplete && len(pending) > 0:
		next = "sudo meow install --extras-only"
	case run.coreComplete:
		next = "Check the installation with meow status."
	case s.mayBePartial:
		next = "Some packages or configuration may already be present. Check the install log before retrying."
	default:
		next = "Resolve the reported issue before retrying."
	}
	if stoppedAt == "" {
		switch {
		case run.coreComplete && len(pending) > 0:
			stoppedAt = "Between optional installs"
		case run.coreComplete:
			stoppedAt = "Finishing setup"
		default:
			stoppedAt = "Starting setup"
		}
	}
	u.Summary("Setup stopped", "Completed", completed, "Stopped at", stoppedAt,
		"Still pending", strings.Join(pending, ", "), "Next step", next, "Install log", u.LogPath())
}

func (e *cliEnv) runInstallExecution(title string, total int, work func(context.Context, func(stack.InstallProgress)) installProgressResult) installProgressResult {
	var status installRunStatus
	finished := e.runInstallProgress(title, total, func(ctx context.Context, report func(stack.InstallProgress)) installProgressResult {
		return work(ctx, func(event stack.InstallProgress) {
			status.observe(event)
			report(event)
		})
	})
	if finished.err != nil {
		status.show(e.ui, finished, e.dry)
	}
	return finished
}
