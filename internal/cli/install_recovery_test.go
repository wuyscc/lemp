package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"meow/internal/core/stack"
	"meow/internal/core/ui"
)

func TestInstallRecoveryShowsOnlySafeNextSteps(t *testing.T) {
	type progress = stack.InstallProgress
	for _, tc := range []struct {
		name         string
		coreComplete bool
		events       []progress
		extras       []stack.PreparedExtra
		err          error
		want         []string
		omit         string
	}{
		{
			name: "stopped before any changes",
			events: []progress{
				{ID: "freshness", Name: "Checking the server", State: stack.InstallRunning, ReadOnly: true},
			},
			err:  context.Canceled,
			want: []string{"Resolve the reported issue before retrying."},
			omit: "Some packages",
		},
		{
			name: "partial install without a verified checkpoint",
			events: []progress{
				{ID: "system", Name: "Preparing the system", State: stack.InstallDone},
				{ID: "php", Name: "Installing PHP", Detail: "PHP 8.3 (1 of 1)", State: stack.InstallRunning},
				{ID: "php", Name: "Installing PHP", State: stack.InstallFailed},
			},
			err:  errors.New("package installation failed"),
			want: []string{"Completed", "Preparing the system", "Installing PHP (PHP 8.3 (1 of 1))", "Check the install log before retrying."},
			omit: "--resume",
		},
		{
			name: "verified checkpoint",
			events: []progress{
				{ID: "checkpoint", Name: "Saving the recovery checkpoint", State: stack.InstallDone},
				{ID: "tune", Name: "Tuning for this server", State: stack.InstallFailed},
			},
			err:  &stack.InstallInterruptedError{},
			want: []string{"Stopped at", "Tuning for this server", "Next step", "sudo meow install --resume"},
		},
		{
			name:         "optional setup failure",
			coreComplete: true,
			events: []progress{
				{ID: "composer-setup", Name: "Composer milestone", State: stack.InstallDone, Extra: stack.PreparedExtra{Name: "composer"}},
				{ID: "extra:panel", Name: "Installing Control panel for panel.example.com", State: stack.InstallFailed},
			},
			extras: []stack.PreparedExtra{{Name: "composer"}, {Name: "panel", Domain: "panel.example.com"}, {Name: "wp"}},
			err:    &stack.ExtraFailure{Extra: "panel", Domain: "panel.example.com", Err: errors.New("panel setup failed")},
			want:   []string{"Core stack installed, Composer", "Still pending", "WordPress", "MEOW_PANEL_DOMAIN=panel.example.com meow install --extras-only"},
			omit:   "--resume",
		},
		{
			name:         "interruption after a skipped choice",
			coreComplete: true,
			events: []progress{
				{ID: "certbot-setup", State: stack.InstallSkipped, Extra: stack.PreparedExtra{Name: "certbot"}},
				{ID: "composer-setup", State: stack.InstallDone, Extra: stack.PreparedExtra{Name: "composer"}, ExtraIndex: 1},
			},
			extras: []stack.PreparedExtra{{Name: "certbot"}, {Name: "composer"}, {Name: "wp"}},
			err:    context.Canceled,
			want:   []string{"Core stack installed, Composer", "Between optional installs", "WordPress"},
			omit:   "Composer, WordPress",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := installRunStatus{coreComplete: tc.coreComplete}
			for _, event := range tc.events {
				status.observe(event)
			}
			var out bytes.Buffer
			status.show(ui.New(ui.Options{Out: &out, LogPath: "/dev/null"}), tc.extras, tc.err, false)
			for _, fragment := range append(tc.want, "Install log") {
				if !strings.Contains(out.String(), fragment) {
					t.Errorf("missing %q in:\n%s", fragment, out.String())
				}
			}
			if tc.omit != "" && strings.Contains(out.String(), tc.omit) {
				t.Errorf("unexpected %q in:\n%s", tc.omit, out.String())
			}
		})
	}
}
