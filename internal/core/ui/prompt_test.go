package ui

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func newP(in string, env map[string]string) (*Prompter, *bytes.Buffer, *bytes.Buffer) {
	var out, errb bytes.Buffer
	p := &Prompter{
		UI:     New(Options{Out: &out, Err: &errb}),
		In:     strings.NewReader(in),
		Getenv: func(k string) string { return env[k] },
	}
	return p, &out, &errb
}

var opts = []Option{{"a", "Alpha"}, {"b", "Beta"}, {"c", "Gamma"}}

func TestAskPresetBeatsInputAndEchoes(t *testing.T) {
	p, out, _ := newP("typed\n", map[string]string{"MEOW_NAME": "preset"})
	got, err := p.Ask("NAME", "Your name?", "def")
	if err != nil || got != "preset" {
		t.Fatalf("got %q, %v", got, err)
	}
	if out.String() != "  ? Your name? preset\n" {
		t.Fatalf("out %q", out.String())
	}
}

func TestAskReadsLineAndDefault(t *testing.T) {
	p, out, _ := newP("bob\n\n", nil)
	if got, _ := p.Ask("N", "Q", "def"); got != "bob" {
		t.Fatalf("got %q", got)
	}
	if out.String() != "  ? Q [def]: " {
		t.Fatalf("out %q", out.String())
	}
	if got, _ := p.Ask("N", "Q", "def"); got != "def" {
		t.Fatalf("got %q", got)
	}
}

func TestYesReturnsDefaultsWithoutReading(t *testing.T) {
	p, out, _ := newP("n\n", map[string]string{"MEOW_YES": "1"})
	if v, err := p.Ask("A", "Q", "d"); v != "d" || err != nil {
		t.Fatal(v, err)
	}
	if v, err := p.AskYN("B", "Q", true); !v || err != nil {
		t.Fatal(v, err)
	}
	if v, err := p.Choose("C", "Q", "b", opts); v != "b" || err != nil {
		t.Fatal(v, err)
	}
	rest, _ := io.ReadAll(p.In)
	if string(rest) != "n\n" {
		t.Fatalf("input consumed: %q", rest)
	}
	// bash prints nothing for Ask/AskYN under MEOW_YES, only Choose's menu.
	if want := "\n  Q\n    1) Alpha\n    2) Beta\n    3) Gamma\n"; out.String() != want {
		t.Fatalf("MEOW_YES printed %q want %q", out.String(), want)
	}
}

func TestAskYN(t *testing.T) {
	cases := []struct {
		in   string
		def  bool
		want bool
	}{{"n\n", true, false}, {"Yes\n", false, true}, {"\n", true, true}, {"\n", false, false}}
	for _, c := range cases {
		p, _, _ := newP(c.in, nil)
		got, err := p.AskYN("X", "Q", c.def)
		if err != nil || got != c.want {
			t.Errorf("%q def=%v: got %v %v", c.in, c.def, got, err)
		}
	}
	p, out, _ := newP("\n", nil)
	_, _ = p.AskYN("X", "Q", true)
	_, _ = p.AskYN("X", "Q", false)
	_, _ = p.AskYN("X", "Q", false)
	if want := "  ? Q [Y/n]: " + "  ? Q [y/N]: " + "  ? Q [y/N]: "; out.String() != want {
		t.Fatalf("out %q want %q", out.String(), want)
	}
}

func TestAskYNPreset(t *testing.T) {
	p, out, _ := newP("", map[string]string{"MEOW_X": "yes"})
	if v, _ := p.AskYN("X", "Q", false); !v {
		t.Fatal("want true")
	}
	if out.String() != "  ? Q yes\n" {
		t.Fatalf("out %q", out.String())
	}
}

func TestChooseMenuAndDefault(t *testing.T) {
	p, out, _ := newP("\n", nil)
	got, err := p.Choose("C", "Pick one", "b", opts)
	if err != nil || got != "b" {
		t.Fatal(got, err)
	}
	want := "\n  Pick one\n    1) Alpha\n    2) Beta\n    3) Gamma\n  > Choose [2]: "
	if out.String() != want {
		t.Fatalf("out %q want %q", out.String(), want)
	}
}

func TestChoosePick(t *testing.T) {
	p, _, _ := newP("2\n", nil)
	if got, _ := p.Choose("C", "Q", "a", opts); got != "b" {
		t.Fatalf("got %q", got)
	}
}

func TestChooseInvalidLoops(t *testing.T) {
	p, _, errb := newP("x\n0\n3\n", nil)
	got, err := p.Choose("C", "Q", "a", opts)
	if err != nil || got != "c" {
		t.Fatal(got, err)
	}
	if n := strings.Count(errb.String(), "Enter a number from 1 to 3."); n != 2 {
		t.Fatalf("warnings %d: %q", n, errb.String())
	}
	p, _, _ = newP("4\n1\n", nil)
	if got, _ := p.Choose("C", "Q", "a", opts); got != "a" {
		t.Fatalf("got %q", got)
	}
}

func TestChoosePresetAsIs(t *testing.T) {
	p, out, _ := newP("", map[string]string{"MEOW_C": "zzz"})
	if got, _ := p.Choose("C", "Q", "a", opts); got != "zzz" {
		t.Fatalf("got %q", got)
	}
	if out.String() != "  ? Q zzz\n" {
		t.Fatalf("out %q", out.String())
	}
}

func TestEOFAndNilIn(t *testing.T) {
	p, _, _ := newP("x\n", nil)
	if _, err := p.Choose("C", "Q", "a", opts); !errors.Is(err, ErrNoInput) {
		t.Fatalf("err %v", err)
	}
	p, _, _ = newP("", nil)
	if _, err := p.Ask("A", "Q", ""); !errors.Is(err, ErrNoInput) {
		t.Fatalf("err %v", err)
	}
	p, _, _ = newP("", nil)
	p.In = nil
	if _, err := p.AskYN("A", "Q", true); !errors.Is(err, ErrNoInput) {
		t.Fatalf("err %v", err)
	}
}

func TestNoInputNamesPreset(t *testing.T) {
	for name, ask := range map[string]func(*Prompter) error{
		"Choose": func(p *Prompter) error {
			_, err := p.Choose("DB_ENGINE", "Database engine", "a", opts)
			return err
		},
		"Ask": func(p *Prompter) error {
			_, err := p.Ask("DB_ENGINE", "Database engine", "")
			return err
		},
		"AskSecret": func(p *Prompter) error {
			_, err := p.AskSecret("DB_ENGINE", "Database engine")
			return err
		},
		"Confirm": func(p *Prompter) error {
			_, err := p.Confirm("DB_ENGINE", "Database engine")
			return err
		},
	} {
		p, _, _ := newP("", nil)
		p.In = nil
		err := ask(p)
		if !errors.Is(err, ErrNoInput) {
			t.Errorf("%s: err %v, want ErrNoInput", name, err)
			continue
		}
		want := `no answer for "Database engine": set MEOW_DB_ENGINE or run in a terminal`
		if err.Error() != want {
			t.Errorf("%s: err %q, want %q", name, err, want)
		}
	}
}

func TestColourStyling(t *testing.T) {
	var out bytes.Buffer
	p := &Prompter{UI: New(Options{Out: &out, Colour: true}), In: strings.NewReader("\n"), Getenv: func(string) string { return "" }}
	_, _ = p.Choose("C", "Q", "a", opts)
	for _, s := range []string{"\033[1mQ\033[0m", "\033[36m1)\033[0m", "\033[36m>\033[0m Choose \033[2m[1]\033[0m: "} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("missing %q in %q", s, out.String())
		}
	}
}

func TestAskYNPresets(t *testing.T) {
	for v, want := range map[string]bool{"y": true, "no": false} {
		p, _, _ := newP("", map[string]string{"MEOW_X": v})
		if got, err := p.AskYN("X", "Q", !want); err != nil || got != want {
			t.Errorf("preset %q: %v %v", v, got, err)
		}
	}
	p, _, _ := newP("y\n", map[string]string{"MEOW_X": ""})
	if got, err := p.AskYN("X", "Q", false); err != nil || !got {
		t.Errorf("empty preset should read input: %v %v", got, err)
	}
}

func TestCRLFAndBlanks(t *testing.T) {
	p, _, _ := newP("y\r\n", nil)
	if got, err := p.AskYN("X", "Q", false); err != nil || !got {
		t.Fatal(got, err)
	}
	p, _, _ = newP(" 2 \n", nil)
	if got, err := p.Choose("C", "Q", "a", opts); err != nil || got != "b" {
		t.Fatal(got, err)
	}
	p, _, _ = newP(" \t \n", nil)
	if got, _ := p.Ask("A", "Q", "def"); got != "def" {
		t.Fatalf("got %q", got)
	}
}

func TestUnterminatedFinalLine(t *testing.T) {
	p, _, _ := newP("bob", nil)
	if got, err := p.Ask("A", "Q", ""); err != nil || got != "bob" {
		t.Fatal(got, err)
	}
	if _, err := p.Ask("A", "Q", ""); !errors.Is(err, ErrNoInput) {
		t.Fatalf("err %v", err)
	}
}

func TestAskSecret(t *testing.T) {
	p, out, _ := newP("typed\n", map[string]string{"MEOW_PASS": "s3cr3t"})
	got, err := p.AskSecret("PASS", "Password")
	if err != nil || got != "s3cr3t" {
		t.Fatalf("preset: got %q, %v", got, err)
	}
	if strings.Contains(out.String(), "s3cr3t") || out.String() != "  ? Password (hidden)\n" {
		t.Fatalf("preset output leaked or unexpected: %q", out.String())
	}

	p, out, _ = newP("my-secret\n", nil)
	got, err = p.AskSecret("PASS", "Password")
	if err != nil || got != "my-secret" {
		t.Fatalf("read: got %q, %v", got, err)
	}
	if out.String() != "  ? Password: " {
		t.Fatalf("read output: %q", out.String())
	}

	p, out, _ = newP("ignored\n", map[string]string{"MEOW_YES": "1"})
	got, err = p.AskSecret("PASS", "Password")
	if err != nil || got != "" || out.String() != "" {
		t.Fatalf("MEOW_YES: got %q, %v, out %q", got, err, out.String())
	}
}
