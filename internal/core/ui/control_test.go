package ui

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"meow/internal/core/sys"
)

// Output of a site user's code must not drive root's terminal.
func TestRunStripsControlCharactersOfUserCommands(t *testing.T) {
	const hostile = "a\x1b]0;x\x07b\r\x00c\u009b2Jd\x9b3Je\x7f\tf é\n"
	const clean = "a]0;xbc2Jd3Je\tf é\n"
	for _, tc := range []struct {
		user, want, name string
		diagnostics      bool
		log              bool
	}{
		{name: "logged", user: "s_a", want: clean, log: true},
		{name: "diagnostics", user: "s_a", want: clean, diagnostics: true},
		{name: "root command is unchanged", want: hostile, log: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := sys.NewFake()
			fake.On("x", sys.Result{Stdout: []byte(hostile), Stderr: []byte(hostile)}, &sys.ExitError{Code: 1})
			var out bytes.Buffer
			o := Options{Out: &out, Err: &out, Runner: fake, DebugDir: t.TempDir()}
			if tc.log {
				o.LogPath = filepath.Join(t.TempDir(), "log")
			}
			u := New(o)
			run := u.Run
			if tc.diagnostics {
				run = u.RunWithDiagnostics
			}
			if err := run(context.Background(), "x", sys.Cmd{Name: "x", User: tc.user}); err == nil {
				t.Fatal("expected an error")
			}
			shown := out.String()
			if tc.log {
				b, err := os.ReadFile(o.LogPath)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(b), tc.want+tc.want) {
					t.Errorf("log = %q", b)
				}
			}
			if !strings.Contains(shown, strings.TrimSuffix(tc.want, "\n")) {
				t.Errorf("shown = %q", shown)
			}
			if tc.user != "" && (!utf8.ValidString(shown) || strings.ContainsAny(shown, "\x1b\x07\x00\x7f\u009b")) {
				t.Errorf("control characters shown: %q", shown)
			}
		})
	}
}
