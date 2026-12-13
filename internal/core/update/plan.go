package update

import "fmt"

// planInput is what Run knows when it decides what to do next.
type planInput struct {
	// pending is the asset of a staged release installation, "" when none.
	// A read-only local run (--file with check-only or dry-run) never reads
	// the checkpoint, so pending is "" there (openReleaseInstallation).
	pending   string
	local     bool // installing a verified local archive (--file)
	checkOnly bool
	dryRun    bool
	// release is the checked release, nil until Run has checked it.
	release *CheckResult
	// needsHostState reports that an up-to-date release still has to set up
	// shared state. Run asks only when the release is up to date.
	needsHostState bool
}

// planStep is the action Run takes after printing a plan's lines.
type planStep int

const (
	// stepDone stops: nothing to install, or the caller only wanted to look.
	stepDone planStep = iota
	// stepResume finishes the pending installation without a release check.
	stepResume
	// stepCheck checks the release and plans again with it.
	stepCheck
	// stepResumeChecked checks the local archive, then finishes the pending
	// installation only if the archive matches it.
	stepResumeChecked
	// stepInstall asks for confirmation, then fetches and installs the release.
	stepInstall
)

// planLine is one line of update output.
type planLine struct {
	ok   bool // printed as success, otherwise as info
	text string
}

// updatePlan is the output and action Run carries out next.
type updatePlan struct {
	lines []planLine
	step  planStep
}

func infoLine(format string, a ...any) planLine {
	return planLine{text: fmt.Sprintf(format, a...)}
}

func dryRunLine(what string) planLine { return infoLine("[dry-run] %s", what) }

// planUpdate decides Run's next action. It does no I/O; Run checks the
// release when the plan says stepCheck or stepResumeChecked and plans again.
func planUpdate(in planInput) updatePlan {
	if in.pending != "" && !in.local {
		lines := []planLine{infoLine("Pending release installation: %s", in.pending)}
		switch {
		case in.checkOnly:
			return updatePlan{lines: append(lines, infoLine("Run 'meow update' to finish it.")), step: stepDone}
		case in.dryRun:
			return updatePlan{lines: append(lines, dryRunLine("would finish the pending release installation")), step: stepDone}
		}
		return updatePlan{lines: lines, step: stepResume}
	}
	if in.pending != "" {
		return updatePlan{step: stepResumeChecked}
	}
	res := in.release
	if res == nil {
		return updatePlan{step: stepCheck}
	}

	var lines []planLine
	switch {
	case !res.UpdateAvailable:
		if res.CurrentVersion != "" {
			lines = append(lines, planLine{ok: true, text: fmt.Sprintf("meow-lemp is up to date (%s)", res.CurrentVersion)})
		} else {
			lines = append(lines, planLine{ok: true, text: "meow-lemp is up to date"})
		}
		if !in.needsHostState {
			return updatePlan{lines: lines, step: stepDone}
		}
		lines = append(lines, infoLine("Shared state setup is pending"))
	case res.RemoteVersion != "" && res.CurrentVersion != "":
		lines = append(lines, infoLine("Update available: %s (%s -> %s)", res.Asset, res.CurrentVersion, res.RemoteVersion))
	case res.RemoteVersion != "":
		lines = append(lines, infoLine("Update available: %s (%s)", res.Asset, res.RemoteVersion))
	case res.CurrentVersion != "":
		lines = append(lines, infoLine("Update available: %s (current: %s)", res.Asset, res.CurrentVersion))
	default:
		lines = append(lines, infoLine("Update available: %s", res.Asset))
	}

	switch {
	case in.checkOnly && in.local:
		return updatePlan{lines: append(lines, infoLine("Run 'meow update --file' with this archive to install it.")), step: stepDone}
	case in.checkOnly:
		return updatePlan{lines: append(lines, infoLine("Run 'meow update' to install it.")), step: stepDone}
	case in.dryRun && in.local:
		return updatePlan{lines: append(lines, dryRunLine(fmt.Sprintf("would install verified local release %s", res.Asset))), step: stepDone}
	case in.dryRun:
		return updatePlan{lines: append(lines, dryRunLine(fmt.Sprintf("would download and install %s from %s", res.Asset, res.ReleaseURL))), step: stepDone}
	}
	return updatePlan{lines: lines, step: stepInstall}
}
