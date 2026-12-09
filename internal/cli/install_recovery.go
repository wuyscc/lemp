package cli

import (
	"context"
	"errors"
	"slices"
	"strings"

	"meow/internal/core/stack"
	"meow/internal/core/ui"
)

// installRunStatus records actual outcomes from the same events as the live view.
type installRunStatus struct {
	completed       []string
	completedExtras []string
	finishedExtras  map[int]struct{}
	current         stack.InstallProgress
	stopped         stack.InstallProgress
	mayBePartial    bool
	coreComplete    bool
}

func (s *installRunStatus) observe(event stack.InstallProgress) {
	switch event.State {
	case stack.InstallRunning:
		s.current = event
		if !event.ReadOnly {
			s.mayBePartial = true
		}
	case stack.InstallDone, stack.InstallSkipped:
		if event.Extra.Name != "" {
			if s.finishedExtras == nil {
				s.finishedExtras = make(map[int]struct{})
			}
			s.finishedExtras[event.ExtraIndex] = struct{}{}
			if event.State == stack.InstallDone {
				label := stack.ExtraLabel(event.Extra.Name)
				if event.Extra.Domain != "" {
					label += " for " + event.Extra.Domain
				}
				s.completedExtras = append(s.completedExtras, label)
			}
		} else if event.State == stack.InstallDone {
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

func (s installRunStatus) show(u *ui.UI, extras []stack.PreparedExtra, err error, dry bool) {
	completed := strings.Join(s.completed, ", ")
	if completed == "" {
		completed = "No install milestones completed"
	}
	if s.coreComplete && !dry {
		completed = "Core stack installed"
		if len(s.completedExtras) > 0 {
			completed += ", " + strings.Join(s.completedExtras, ", ")
		}
	}
	stopped := s.stopped
	if stopped.Name == "" {
		stopped = s.current
	}
	var pending []stack.PreparedExtra
	for i, extra := range extras {
		if _, finished := s.finishedExtras[i]; !finished {
			pending = append(pending, extra)
		}
	}
	var interrupted *stack.InstallInterruptedError
	var failedExtra *stack.ExtraFailure
	stoppedAt := stopped.Name
	if stopped.Detail != "" {
		stoppedAt += " (" + stopped.Detail + ")"
	}
	var next string
	switch {
	case errors.As(err, &interrupted):
		next = "sudo meow install --resume"
	case dry:
		next = "Review the error, then try the preview again."
	case errors.As(err, &failedExtra):
		if stoppedAt == "" {
			stoppedAt = "Installing " + stack.ExtraLabel(failedExtra.Extra)
		}
		assignments := "MEOW_EXTRAS=" + failedExtra.Extra
		if failedExtra.Domain != "" {
			assignments += " MEOW_" + strings.ToUpper(failedExtra.Extra) + "_DOMAIN=" + failedExtra.Domain
		}
		next = "sudo env " + assignments + " meow install --extras-only"
		failed := stack.PreparedExtra{Name: failedExtra.Extra, Domain: failedExtra.Domain}
		if index := slices.Index(pending, failed); index >= 0 {
			pending = slices.Delete(pending, index, index+1)
		}
	case s.coreComplete && len(pending) > 0:
		next = "sudo meow install --extras-only"
	case s.coreComplete:
		next = "Check the installation with meow status."
	case s.mayBePartial:
		next = "Some packages or configuration may already be present. Check the install log before retrying."
	default:
		next = "Resolve the reported issue before retrying."
	}
	if stoppedAt == "" {
		switch {
		case s.coreComplete && len(pending) > 0:
			stoppedAt = "Between optional installs"
		case s.coreComplete:
			stoppedAt = "Finishing setup"
		default:
			stoppedAt = "Starting setup"
		}
	}
	var pendingLabels []string
	if s.coreComplete {
		for _, extra := range pending {
			pendingLabels = append(pendingLabels, stack.ExtraLabel(extra.Name))
		}
	}
	u.Summary("Setup stopped", "Completed", completed, "Stopped at", stoppedAt,
		"Still pending", strings.Join(pendingLabels, ", "), "Next step", next, "Install log", u.LogPath())
}

func (e *cliEnv) runInstallExecution(title string, interactive bool, extras preparedInstallExtras, work func(context.Context, func(stack.InstallProgress)) installProgressResult) installProgressResult {
	var status installRunStatus
	finished := e.runInstallProgress(title, interactive, func(ctx context.Context, report func(stack.InstallProgress)) installProgressResult {
		return work(ctx, func(event stack.InstallProgress) {
			status.observe(event)
			report(event)
		})
	})
	if finished.err != nil {
		status.coreComplete = finished.coreComplete
		status.show(e.ui, extras.choices(), finished.err, e.dry)
	}
	return finished
}
