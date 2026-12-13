package update

import (
	"reflect"
	"testing"
)

func TestPlanUpdate(t *testing.T) {
	ok := func(text string) planLine { return planLine{ok: true, text: text} }
	inf := func(text string) planLine { return planLine{text: text} }
	available := &CheckResult{UpdateAvailable: true, Asset: "a.tar.gz", ReleaseURL: "https://r", CurrentVersion: "v1.0.0", RemoteVersion: "v1.2.0"}
	current := &CheckResult{Asset: "a.tar.gz", CurrentVersion: "v1.2.0"}

	cases := []struct {
		name  string
		in    planInput
		lines []planLine
		step  planStep
	}{
		{"pending resumes", planInput{pending: "a.tar.gz"},
			[]planLine{inf("Pending release installation: a.tar.gz")}, stepResume},
		{"pending check only", planInput{pending: "a.tar.gz", checkOnly: true},
			[]planLine{inf("Pending release installation: a.tar.gz"), inf("Run 'meow update' to finish it.")}, stepDone},
		{"pending dry run", planInput{pending: "a.tar.gz", dryRun: true},
			[]planLine{inf("Pending release installation: a.tar.gz"), inf("[dry-run] would finish the pending release installation")}, stepDone},
		{"pending ignores a checked release", planInput{pending: "a.tar.gz", release: available},
			[]planLine{inf("Pending release installation: a.tar.gz")}, stepResume},
		{"local pending resumes after the check", planInput{pending: "a.tar.gz", local: true}, nil, stepResumeChecked},
		{"local pending resumes even with a release", planInput{pending: "a.tar.gz", local: true, release: available}, nil, stepResumeChecked},
		{"local pending check only reports the archive", planInput{pending: "a.tar.gz", local: true, checkOnly: true, release: available},
			[]planLine{inf("Update available: a.tar.gz (v1.0.0 -> v1.2.0)"), inf("Run 'meow update --file' with this archive to install it.")}, stepDone},
		{"local pending dry run reports the archive", planInput{pending: "a.tar.gz", local: true, dryRun: true, release: available},
			[]planLine{inf("Update available: a.tar.gz (v1.0.0 -> v1.2.0)"), inf("[dry-run] would install verified local release a.tar.gz")}, stepDone},
		{"unchecked needs a check", planInput{}, nil, stepCheck},
		{"unchecked local needs a check", planInput{local: true, checkOnly: true}, nil, stepCheck},
		{"up to date", planInput{release: current},
			[]planLine{ok("meow-lemp is up to date (v1.2.0)")}, stepDone},
		{"up to date without a version", planInput{release: &CheckResult{}},
			[]planLine{ok("meow-lemp is up to date")}, stepDone},
		{"up to date with host state pending installs", planInput{release: current, needsHostState: true},
			[]planLine{ok("meow-lemp is up to date (v1.2.0)"), inf("Shared state setup is pending")}, stepInstall},
		{"up to date with host state pending check only", planInput{release: current, needsHostState: true, checkOnly: true},
			[]planLine{ok("meow-lemp is up to date (v1.2.0)"), inf("Shared state setup is pending"), inf("Run 'meow update' to install it.")}, stepDone},
		{"update available installs", planInput{release: available},
			[]planLine{inf("Update available: a.tar.gz (v1.0.0 -> v1.2.0)")}, stepInstall},
		{"update available remote version only", planInput{release: &CheckResult{UpdateAvailable: true, Asset: "a.tar.gz", RemoteVersion: "v1.2.0"}},
			[]planLine{inf("Update available: a.tar.gz (v1.2.0)")}, stepInstall},
		{"update available current version only", planInput{release: &CheckResult{UpdateAvailable: true, Asset: "a.tar.gz", CurrentVersion: "v1.0.0"}},
			[]planLine{inf("Update available: a.tar.gz (current: v1.0.0)")}, stepInstall},
		{"update available without versions", planInput{release: &CheckResult{UpdateAvailable: true, Asset: "a.tar.gz"}},
			[]planLine{inf("Update available: a.tar.gz")}, stepInstall},
		{"check only", planInput{checkOnly: true, release: available},
			[]planLine{inf("Update available: a.tar.gz (v1.0.0 -> v1.2.0)"), inf("Run 'meow update' to install it.")}, stepDone},
		{"dry run", planInput{dryRun: true, release: available},
			[]planLine{inf("Update available: a.tar.gz (v1.0.0 -> v1.2.0)"), inf("[dry-run] would download and install a.tar.gz from https://r")}, stepDone},
		{"check only wins over dry run", planInput{checkOnly: true, dryRun: true, release: available},
			[]planLine{inf("Update available: a.tar.gz (v1.0.0 -> v1.2.0)"), inf("Run 'meow update' to install it.")}, stepDone},
		{"local installs", planInput{local: true, release: available},
			[]planLine{inf("Update available: a.tar.gz (v1.0.0 -> v1.2.0)")}, stepInstall},
		{"local up to date", planInput{local: true, release: current},
			[]planLine{ok("meow-lemp is up to date (v1.2.0)")}, stepDone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := planUpdate(tc.in)
			if got.step != tc.step || !reflect.DeepEqual(got.lines, tc.lines) {
				t.Fatalf("planUpdate = step %d lines %+v, want step %d lines %+v", got.step, got.lines, tc.step, tc.lines)
			}
		})
	}
}
