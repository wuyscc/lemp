package cli

import (
	"bytes"
	"strings"
	"testing"
)

func run(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := Run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestVersion(t *testing.T) {
	for _, a := range []string{"version", "--version"} {
		code, out, _ := run(a)
		if code != 0 || out != "meow dev\n" {
			t.Errorf("%s: code=%d out=%q", a, code, out)
		}
	}
}

func TestHelp(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}, {}} {
		code, out, _ := run(args...)
		if code != 0 || !strings.Contains(out, "Usage:") {
			t.Errorf("%v: code=%d out=%q", args, code, out)
		}
	}
}

func TestUnknownCommand(t *testing.T) {
	code, out, errs := run("bogus")
	if code != 1 || out != "" || !strings.Contains(errs, "Usage:") {
		t.Errorf("code=%d out=%q err=%q", code, out, errs)
	}
}

func TestStubReportsNotImplemented(t *testing.T) {
	code, out, errs := run("site", "add", "x.com")
	if code != 1 || out != "" || !strings.Contains(errs, "site: not yet implemented") {
		t.Errorf("code=%d out=%q err=%q", code, out, errs)
	}
}

func TestHelpListsGroupsAndCommands(t *testing.T) {
	_, out, _ := run("help")
	for _, want := range []string{"Setup", "Sites", "Apps", "Info", "install", "site", "ssl", "version"} {
		if !strings.Contains(out, want) {
			t.Errorf("help is missing %q:\n%s", want, out)
		}
	}
}

func TestVersionRejectsArgs(t *testing.T) {
	if code, _, _ := run("version", "extra"); code != 1 {
		t.Errorf("code=%d, want 1", code)
	}
}
