package secrets

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/sys"
)

const (
	lineVersion = "systemd-creds --version"
	lineEncrypt = "systemd-creds encrypt --with-key=host --name=meow-lemp-credentials - -"
	lineDecrypt = "systemd-creds decrypt --name=meow-lemp-credentials - -"
)

var wrappedBlob = []byte("WRAPPED-BLOB-FROM-SYSTEMD-CREDS\n")

// credsRunner records every call in a sys.Fake (so Lines/Stdins can be
// asserted) and behaves like a round-tripping systemd-creds: decrypt returns
// whatever encrypt was last fed, provided it is given the blob encrypt returned.
type credsRunner struct {
	*sys.Fake
	last []byte
}

func (r *credsRunner) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	res, err := r.Fake.Run(ctx, c)
	if err != nil {
		return res, err
	}
	stdins := r.Fake.Stdins()
	in := stdins[len(stdins)-1]
	switch c.String() {
	case lineEncrypt:
		r.last = append([]byte(nil), in...)
		return sys.Result{Stdout: append([]byte(nil), wrappedBlob...)}, nil
	case lineDecrypt:
		if !bytes.Equal(in, wrappedBlob) {
			return sys.Result{ExitCode: 1}, &sys.ExitError{Cmd: c, Code: 1}
		}
		return sys.Result{Stdout: append([]byte(nil), r.last...)}, nil
	}
	return res, nil
}

// rawKeySealer returns a Sealer over a plain key file holding key.
func rawKeySealer(t *testing.T, key []byte) *Sealer {
	t.Helper()
	p := filepath.Join(t.TempDir(), "raw.key")
	if err := os.WriteFile(p, key, 0o600); err != nil {
		t.Fatal(err)
	}
	return &Sealer{Path: p}
}

func assertNoKeyInArgs(t *testing.T, f *sys.Fake, key []byte) {
	t.Helper()
	for _, c := range f.Calls() {
		for _, a := range append([]string{c.Name}, c.Args...) {
			if strings.Contains(a, string(key)) {
				t.Fatalf("raw key in argv of %q", c.String())
			}
		}
		for _, e := range c.Env {
			if strings.Contains(e, string(key)) {
				t.Fatalf("raw key in env of %q", c.String())
			}
		}
	}
	for _, l := range f.Lines() {
		if strings.Contains(l, string(key)) {
			t.Fatalf("raw key in line %q", l)
		}
	}
}

func TestWrappedKey(t *testing.T) {
	// Opening an existing wrapped key file: decrypt is fed the blob on stdin.
	raw := bytes.Repeat([]byte{0x42}, 32)
	p := filepath.Join(t.TempDir(), "credentials.key")
	if err := os.WriteFile(p, append([]byte(wrappedPrefix), wrappedBlob...), 0o400); err != nil {
		t.Fatal(err)
	}
	f := sys.NewFake()
	f.On(lineDecrypt, sys.Result{Stdout: raw}, nil)
	s := &Sealer{Path: p, Runner: f} // Wrap not needed to read a wrapped file
	out, err := s.SealCtx("credentials.enc", []byte("pw"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := rawKeySealer(t, raw).OpenCtx("credentials.enc", out); err != nil || string(got) != "pw" {
		t.Fatalf("not sealed under the unwrapped key: %q, %v", got, err)
	}
	if l := f.Lines(); len(l) != 1 || l[0] != lineDecrypt {
		t.Fatalf("calls = %q", l)
	}
	if in := f.Stdins()[0]; !bytes.Equal(in, wrappedBlob) {
		t.Fatalf("decrypt stdin = %q", in)
	}
	assertNoKeyInArgs(t, f, raw)

	// Creating a new wrapped key: the raw key goes only over encrypt's stdin
	// and the file holds prefix + blob.
	p2 := filepath.Join(t.TempDir(), "credentials.key")
	cr := &credsRunner{Fake: sys.NewFake()}
	s2 := &Sealer{Path: p2, Runner: cr, Wrap: true}
	out2, err := s2.SealCtx("c", []byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	// probe, encrypt, verify-decrypt inside wrapKey, then the normal load of
	// the file now on disk (which may be another creator's key).
	want := []string{lineVersion, lineEncrypt, lineDecrypt, lineDecrypt}
	if l := cr.Lines(); strings.Join(l, "|") != strings.Join(want, "|") {
		t.Fatalf("calls = %q, want %q", l, want)
	}
	newRaw := cr.Stdins()[1]
	if len(newRaw) != 32 {
		t.Fatalf("encrypt stdin is %d bytes, want the 32-byte key", len(newRaw))
	}
	assertNoKeyInArgs(t, cr.Fake, newRaw)
	file, err := os.ReadFile(p2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(file, append([]byte(wrappedPrefix), wrappedBlob...)) {
		t.Fatalf("key file = %q", file)
	}
	if bytes.Contains(file, newRaw) {
		t.Fatal("raw key written to the wrapped key file")
	}
	if fi, _ := os.Stat(p2); fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %v", fi.Mode().Perm())
	}
	if got, err := rawKeySealer(t, newRaw).OpenCtx("c", out2); err != nil || string(got) != "new" {
		t.Fatalf("not sealed under the wrapped key: %q, %v", got, err)
	}
	// A fresh Sealer reads it back through decrypt.
	s3 := &Sealer{Path: p2, Runner: cr}
	if got, err := s3.OpenCtx("c", out2); err != nil || string(got) != "new" {
		t.Fatalf("reopen: %q, %v", got, err)
	}
}

func TestWrappedKeyFailuresDoNotFallBack(t *testing.T) {
	p := filepath.Join(t.TempDir(), "credentials.key")
	if err := os.WriteFile(p, append([]byte(wrappedPrefix), wrappedBlob...), 0o600); err != nil {
		t.Fatal(err)
	}
	f := sys.NewFake()
	f.On(lineDecrypt, sys.Result{ExitCode: 1}, &sys.ExitError{Cmd: sys.Cmd{Name: "systemd-creds"}, Code: 1})
	if _, err := (&Sealer{Path: p, Runner: f}).Seal([]byte("x")); err == nil {
		t.Fatal("decrypt failure ignored")
	}
	f.On(lineDecrypt, sys.Result{Stdout: bytes.Repeat([]byte{1}, 33)}, nil)
	if _, err := (&Sealer{Path: p, Runner: f}).Seal([]byte("x")); err == nil {
		t.Fatal("wrong-length unwrapped key accepted")
	}
	f.On(lineDecrypt, sys.Result{Stdout: bytes.Repeat([]byte{1}, 32)}, nil)
	if err := os.Chmod(p, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Sealer{Path: p, Runner: f}).Seal([]byte("x")); err == nil {
		t.Fatal("group-readable wrapped key accepted")
	}

	// Encrypt fails after a successful probe: error, and no key file left.
	p2 := filepath.Join(t.TempDir(), "k")
	f2 := sys.NewFake()
	f2.On(lineEncrypt, sys.Result{ExitCode: 1}, &sys.ExitError{Cmd: sys.Cmd{Name: "systemd-creds"}, Code: 1})
	if _, err := (&Sealer{Path: p2, Runner: f2, Wrap: true}).Seal([]byte("x")); err == nil {
		t.Fatal("encrypt failure ignored")
	}
	if _, err := os.Stat(p2); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("key file created after encrypt failure: %v", err)
	}

	// Round-trip check after encrypt fails (decrypt returns something else).
	f3 := sys.NewFake()
	f3.On(lineEncrypt, sys.Result{Stdout: wrappedBlob}, nil)
	f3.On(lineDecrypt, sys.Result{Stdout: bytes.Repeat([]byte{9}, 32)}, nil)
	if _, err := (&Sealer{Path: p2, Runner: f3, Wrap: true}).Seal([]byte("x")); err == nil {
		t.Fatal("unverified wrap accepted")
	}
	if _, err := os.Stat(p2); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("key file created after verify failure: %v", err)
	}
}

func TestWrapFallsBackWithoutSystemdCreds(t *testing.T) {
	for name, probeErr := range map[string]error{
		"exit 1":    &sys.ExitError{Cmd: sys.Cmd{Name: "systemd-creds"}, Code: 1},
		"not found": errors.New(`exec: "systemd-creds": executable file not found in $PATH`),
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "credentials.key")
			f := sys.NewFake()
			f.On(lineVersion, sys.Result{ExitCode: 1}, probeErr)
			s := &Sealer{Path: p, Runner: f, Wrap: true}
			out, err := s.SealCtx("c", []byte("plain"))
			if err != nil {
				t.Fatal(err)
			}
			if l := f.Lines(); len(l) != 1 || l[0] != lineVersion {
				t.Fatalf("calls = %q", l)
			}
			raw, err := os.ReadFile(p)
			if err != nil || len(raw) != 32 {
				t.Fatalf("plain key file: %d bytes, %v", len(raw), err)
			}
			if got, err := rawKeySealer(t, raw).OpenCtx("c", out); err != nil || string(got) != "plain" {
				t.Fatalf("open: %q, %v", got, err)
			}
		})
	}
	// Wrap false never runs systemd-creds.
	f := sys.NewFake()
	s := &Sealer{Path: filepath.Join(t.TempDir(), "k"), Runner: f}
	if _, err := s.Seal([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if l := f.Lines(); len(l) != 0 {
		t.Fatalf("calls without Wrap = %q", l)
	}
}
