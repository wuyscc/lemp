package cli

import (
	"bytes"
	"strings"
	"testing"

	"meow/internal/core/stack"
	"meow/internal/core/stack/panel"
	"meow/internal/core/ui"
)

func TestInstallCompletionPutsPanelAccessFirst(t *testing.T) {
	for _, tc := range []struct {
		name   string
		access panel.InstallResult
		first  string
	}{
		{name: "HTTPS", access: panel.InstallResult{Domain: "panel.example.com", State: panel.AccessHTTPSReady}, first: "https://panel.example.com/"},
		{name: "HTTP", access: panel.InstallResult{Domain: "panel.example.com", State: panel.AccessHTTPReady}, first: "http://panel.example.com/"},
		{name: "pending HTTPS", access: panel.InstallResult{Domain: "panel.example.com", State: panel.AccessHTTPSPending}, first: "sudo meow ssl panel.example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			u := ui.New(ui.Options{Out: &out, Err: &out})
			panels := []panel.InstallResult{tc.access}
			showPanelNextSteps(u, panels)
			u.Summary("meow install finished", installCompletion(stack.InstallResult{}, preparedInstallPlan{}, panels, 0, "meow status", "/tmp/install.log", false)...)
			output := out.String()
			if first, installed := strings.Index(output, "\n  "+tc.first+"\n"), strings.Index(output, "Web stack"); first < 0 || installed <= first || !strings.Contains(output, "/tmp/install.log") || strings.Count(output, tc.first) != 1 {
				t.Fatalf("unexpected completion summary:\n%s", output)
			}
		})
	}
}
