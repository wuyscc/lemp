package secrets

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

const legacyPlain = "legacy secret"

// legacyKeyPath copies the committed fixture key into a temp dir with mode 0600
// (git does not keep the mode) and returns its path.
func legacyKeyPath(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/legacy.key")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "legacy.key")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func legacySealed(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/legacy.sealed")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newSealer(t *testing.T) *Sealer {
	t.Helper()
	return &Sealer{Path: filepath.Join(t.TempDir(), "k")}
}

func TestLegacyFixtureOpens(t *testing.T) {
	s := &Sealer{Path: legacyKeyPath(t)}
	got, err := s.Open(legacySealed(t))
	if err != nil || string(got) != legacyPlain {
		t.Fatalf("Open = %q, %v", got, err)
	}
	got, err = s.OpenCtx("", legacySealed(t))
	if err != nil || string(got) != legacyPlain {
		t.Fatalf("OpenCtx(\"\") = %q, %v", got, err)
	}
}

func TestLegacyRejectedWithContext(t *testing.T) {
	s := &Sealer{Path: legacyKeyPath(t)}
	got, err := s.OpenCtx("x", legacySealed(t))
	if err == nil || got != nil {
		t.Fatalf("OpenCtx(x, legacy) = %q, %v; want error", got, err)
	}
}

// legacySealWithNonce produces the pre-extension format (nonce | ct+tag, nil
// AAD) with a chosen nonce, to hit the case where a legacy value happens to
// start with the new version byte.
func legacySealWithNonce(t *testing.T, key, nonce, plain []byte) []byte {
	t.Helper()
	blk, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		t.Fatal(err)
	}
	return g.Seal(append([]byte(nil), nonce...), nonce, plain, nil)
}

func TestLegacyStartingWithVersionByteOpens(t *testing.T) {
	p := legacyKeyPath(t)
	key, _ := os.ReadFile(p)
	nonce := []byte{0x01, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}
	for _, plain := range []string{"", "x", "legacy value with 0x01 nonce"} {
		sealed := legacySealWithNonce(t, key, nonce, []byte(plain))
		if sealed[0] != versionV1 {
			t.Fatal("test setup: nonce must start with the version byte")
		}
		s := &Sealer{Path: p}
		got, err := s.Open(sealed)
		if err != nil || string(got) != plain {
			t.Fatalf("Open(%q) = %q, %v", plain, got, err)
		}
		if got, err := s.OpenCtx("ctx", sealed); err == nil || got != nil {
			t.Fatalf("OpenCtx(ctx, legacy) = %q, %v; want error", got, err)
		}
	}
}

func TestRoundTripNewFormat(t *testing.T) {
	s := newSealer(t)
	for _, ctx := range []string{"", "credentials.enc", "panel:totp"} {
		out, err := s.SealCtx(ctx, []byte("hello"))
		if err != nil {
			t.Fatal(err)
		}
		if out[0] != 0x01 {
			t.Fatalf("first byte = %#x, want 0x01", out[0])
		}
		if len(out) != 1+12+len("hello")+16 {
			t.Fatalf("len = %d", len(out))
		}
		got, err := s.OpenCtx(ctx, out)
		if err != nil || string(got) != "hello" {
			t.Fatalf("OpenCtx(%q) = %q, %v", ctx, got, err)
		}
	}
	// Seal is SealCtx(""), Open is OpenCtx("").
	out, err := s.Seal([]byte("v"))
	if err != nil || out[0] != 0x01 {
		t.Fatalf("Seal = %x, %v", out, err)
	}
	if got, err := s.Open(out); err != nil || string(got) != "v" {
		t.Fatalf("Open = %q, %v", got, err)
	}
	if got, err := s.OpenCtx("", out); err != nil || string(got) != "v" {
		t.Fatalf("OpenCtx(\"\") = %q, %v", got, err)
	}
	// Fresh nonce each time.
	a, _ := s.Seal([]byte("same"))
	b, _ := s.Seal([]byte("same"))
	if bytes.Equal(a, b) {
		t.Fatal("two seals of the same plaintext are identical")
	}
}

func TestWrongContextFails(t *testing.T) {
	s := newSealer(t)
	out, err := s.SealCtx("a", []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ctx := range []string{"", "b", "a ", "A"} {
		if got, err := s.OpenCtx(ctx, out); err == nil || got != nil {
			t.Fatalf("OpenCtx(%q) = %q, %v; want error", ctx, got, err)
		}
	}
	if got, err := s.Open(out); err == nil || got != nil {
		t.Fatalf("Open = %q, %v; want error", got, err)
	}
	// And the other way: sealed with empty context, opened with one.
	out, _ = s.Seal([]byte("secret"))
	if got, err := s.OpenCtx("a", out); err == nil || got != nil {
		t.Fatalf("OpenCtx(a, Seal) = %q, %v; want error", got, err)
	}
}

func TestTamperFails(t *testing.T) {
	s := newSealer(t)
	for _, ctx := range []string{"", "c"} {
		out, err := s.SealCtx(ctx, []byte("tamper me"))
		if err != nil {
			t.Fatal(err)
		}
		cases := map[string]int{
			"version":    0,
			"nonce":      1 + 5,
			"ciphertext": 1 + 12 + 2,
			"last":       len(out) - 1,
		}
		for name, i := range cases {
			bad := append([]byte(nil), out...)
			bad[i] ^= 0x01
			if got, err := s.OpenCtx(ctx, bad); err == nil || got != nil {
				t.Fatalf("ctx %q tamper %s: got %q, %v; want error", ctx, name, got, err)
			}
			if got, err := s.Open(bad); err == nil || got != nil {
				t.Fatalf("ctx %q tamper %s via Open: got %q, %v; want error", ctx, name, got, err)
			}
		}
	}
	// Tampered legacy data fails too.
	ls := &Sealer{Path: legacyKeyPath(t)}
	leg := legacySealed(t)
	for _, i := range []int{0, 12, len(leg) - 1} {
		bad := append([]byte(nil), leg...)
		bad[i] ^= 0x01
		if got, err := ls.Open(bad); err == nil || got != nil {
			t.Fatalf("legacy tamper at %d: got %q, %v", i, got, err)
		}
	}
}

func TestShortInput(t *testing.T) {
	s := newSealer(t)
	for _, in := range [][]byte{
		nil,
		{},
		{0x01},
		bytes.Repeat([]byte{0x01}, 13),
		bytes.Repeat([]byte{0x01}, 28),
		bytes.Repeat([]byte{0x00}, 27),
	} {
		if got, err := s.Open(in); err == nil || got != nil {
			t.Fatalf("Open(%d bytes) = %q, %v; want error", len(in), got, err)
		}
		if got, err := s.OpenCtx("c", in); err == nil || got != nil {
			t.Fatalf("OpenCtx(%d bytes) = %q, %v; want error", len(in), got, err)
		}
	}
}

func TestKeyModes(t *testing.T) {
	dir := t.TempDir()
	key := bytes.Repeat([]byte{7}, 32)

	p400 := filepath.Join(dir, "k400")
	if err := os.WriteFile(p400, key, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p400, 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Sealer{Path: p400}).Seal([]byte("x")); err != nil {
		t.Fatalf("0400 key rejected: %v", err)
	}

	p644 := filepath.Join(dir, "k644")
	if err := os.WriteFile(p644, key, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p644, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Sealer{Path: p644}).Seal([]byte("x")); err == nil {
		t.Fatal("0644 key accepted")
	}

	for _, n := range []int{0, 31, 33} {
		p := filepath.Join(dir, "short")
		os.Remove(p)
		if err := os.WriteFile(p, bytes.Repeat([]byte{7}, n), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := (&Sealer{Path: p}).Seal([]byte("x")); err == nil {
			t.Fatalf("%d-byte key accepted", n)
		}
	}

	if _, err := (&Sealer{Path: dir}).Seal([]byte("x")); err == nil {
		t.Fatal("directory accepted as key file")
	}
}

func TestKeyCreatedOnce(t *testing.T) {
	for i := 0; i < 20; i++ {
		p := filepath.Join(t.TempDir(), "k")
		a, b := &Sealer{Path: p}, &Sealer{Path: p}
		var wg sync.WaitGroup
		var outA, outB []byte
		var errA, errB error
		wg.Add(2)
		go func() { defer wg.Done(); outA, errA = a.Seal([]byte("a")) }()
		go func() { defer wg.Done(); outB, errB = b.Seal([]byte("b")) }()
		wg.Wait()
		if errA != nil || errB != nil {
			t.Fatalf("concurrent Seal: %v / %v", errA, errB)
		}
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 || fi.Size() != 32 {
			t.Fatalf("key file mode %v size %d", fi.Mode().Perm(), fi.Size())
		}
		c := &Sealer{Path: p}
		if got, err := c.Open(outA); err != nil || string(got) != "a" {
			t.Fatalf("open A: %q, %v", got, err)
		}
		if got, err := c.Open(outB); err != nil || string(got) != "b" {
			t.Fatalf("open B: %q, %v", got, err)
		}
		ents, _ := os.ReadDir(filepath.Dir(p))
		if len(ents) != 1 {
			t.Fatalf("leftover files: %v", ents)
		}
	}
}

func TestNoKeyPath(t *testing.T) {
	s := &Sealer{}
	if _, err := s.Seal([]byte("x")); !errors.Is(err, ErrNoKey) {
		t.Fatalf("Seal err = %v", err)
	}
	if _, err := s.SealCtx("c", []byte("x")); !errors.Is(err, ErrNoKey) {
		t.Fatalf("SealCtx err = %v", err)
	}
	if _, err := s.Open([]byte("x")); !errors.Is(err, ErrNoKey) {
		t.Fatalf("Open err = %v", err)
	}
	if _, err := s.OpenCtx("c", []byte("x")); !errors.Is(err, ErrNoKey) {
		t.Fatalf("OpenCtx err = %v", err)
	}
	if _, err := s.OpenCtxOrLegacy("c", []byte("x")); !errors.Is(err, ErrNoKey) {
		t.Fatalf("OpenCtxOrLegacy err = %v", err)
	}
}

func TestOpenCtxOrLegacy(t *testing.T) {
	ls := &Sealer{Path: legacyKeyPath(t)}
	if got, err := ls.OpenCtxOrLegacy("totp", legacySealed(t)); err != nil || string(got) != legacyPlain {
		t.Fatalf("OpenCtxOrLegacy(legacy) = %q, %v", got, err)
	}

	s := newSealer(t)
	v1Ctx, err := s.SealCtx("totp", []byte("ctx-val"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.OpenCtxOrLegacy("totp", v1Ctx); err != nil || string(got) != "ctx-val" {
		t.Fatalf("OpenCtxOrLegacy(same ctx) = %q, %v", got, err)
	}
	if got, err := s.OpenCtxOrLegacy("other", v1Ctx); err == nil || got != nil {
		t.Fatalf("OpenCtxOrLegacy(other ctx) = %q, %v; want error", got, err)
	}

	v1Empty, err := s.Seal([]byte("empty-ctx-val"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.OpenCtxOrLegacy("totp", v1Empty); err != nil || string(got) != "empty-ctx-val" {
		t.Fatalf("OpenCtxOrLegacy(empty ctx fallback) = %q, %v", got, err)
	}
}

func TestKeyCreatedInMissingDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "secrets")
	s := &Sealer{Path: filepath.Join(dir, "key")}
	if _, err := s.Seal([]byte("x")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir: %v %v", fi, err)
	}
	if _, err := os.Stat(s.Path); err != nil {
		t.Fatal(err)
	}
}
