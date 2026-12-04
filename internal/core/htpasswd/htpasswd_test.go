package htpasswd

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestApr1KnownVector(t *testing.T) {
	const want = "$apr1$8sFt66rZ$A3wvxF9tNgUV2SZO3lx1m."
	if got := Apr1("myPassword", "8sFt66rZ"); got != want {
		t.Errorf("got %s want %s", got, want)
	}
	if !Verify(want, "myPassword") || Verify(want, "nope") {
		t.Error("Verify wrong")
	}
	if Verify("garbage", "x") {
		t.Error("Verify accepted garbage")
	}
}

func hashOf(t *testing.T, path, user string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if u, h, ok := strings.Cut(l, ":"); ok && u == user {
			return h
		}
	}
	return ""
}

func TestSetVerifySpecialChars(t *testing.T) {
	f := filepath.Join(t.TempDir(), "sub", ".htpasswd")
	const pw = "s3cret p&ss$"
	if err := Set(f, "alice", pw); err != nil {
		t.Fatal(err)
	}
	h := hashOf(t, f, "alice")
	if !Verify(h, pw) {
		t.Error("hash does not verify")
	}
	if Verify(h, "wrong") {
		t.Error("wrong password accepted")
	}
}

func TestReplaceKeepsOthers(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "sub", ".htpasswd")
	for _, c := range [][2]string{{"alice", "old"}, {"bob", "pw2"}, {"alice", "new"}} {
		if err := Set(f, c[0], c[1]); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(f)
	if n := strings.Count(string(b), "\n"); n != 2 {
		t.Errorf("lines = %d, file %q", n, b)
	}
	if strings.Count(string(b), "alice:") != 1 {
		t.Error("duplicate alice")
	}
	if !Verify(hashOf(t, f, "alice"), "new") || Verify(hashOf(t, f, "alice"), "old") {
		t.Error("alice not replaced")
	}
	if !Verify(hashOf(t, f, "bob"), "pw2") {
		t.Error("bob changed")
	}
	st, _ := os.Stat(f)
	if st.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", st.Mode().Perm())
	}
	ents, _ := os.ReadDir(filepath.Dir(f))
	if len(ents) != 1 {
		t.Errorf("temp files left: %v", ents)
	}
}

func TestBadUser(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, ".htpasswd")
	for _, u := range []string{"bad:user", "bad\nuser", "", "a b"} {
		if err := Set(f, u, "x"); err == nil {
			t.Errorf("accepted %q", u)
		}
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("files left: %v", ents)
	}
}

func TestSetErrorLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, ".htpasswd")
	if err := Set(f, "alice", "x"); err != nil {
		t.Fatal(err)
	}
	// fail after the temp file has been created and written
	old := rename
	rename = func(string, string) error { return errors.New("boom") }
	defer func() { rename = old }()
	if err := Set(f, "bob", "y"); err == nil {
		t.Fatal("expected error")
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != ".htpasswd" {
		t.Errorf("temp left or file changed: %v", ents)
	}
	if hashOf(t, f, "bob") != "" {
		t.Error("failed Set modified the file")
	}
}

func TestApr1MatchesOpenSSL(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl not installed")
	}
	if out, err := exec.Command("openssl", "passwd", "-apr1", "-salt", "abcdefgh", "x").CombinedOutput(); err != nil {
		t.Skipf("openssl lacks -apr1: %v: %s", err, out)
	}
	rng := rand.New(rand.NewSource(1))
	const al = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	pwchars := "abcXYZ019 !&$\\'\"-_"
	for i := 0; i < 20; i++ {
		salt := make([]byte, 8)
		for j := range salt {
			salt[j] = al[rng.Intn(len(al))]
		}
		pw := make([]byte, 1+rng.Intn(40))
		for j := range pw {
			pw[j] = pwchars[rng.Intn(len(pwchars))]
		}
		cmd := exec.Command("openssl", "passwd", "-apr1", "-salt", string(salt), "-stdin")
		cmd.Stdin = strings.NewReader(string(pw))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("openssl failed: %v", err)
		}
		want := strings.TrimSpace(string(out))
		if got := Apr1(string(pw), string(salt)); got != want {
			t.Errorf("%s: got %s want %s", fmt.Sprintf("pw=%q salt=%s", pw, salt), got, want)
		}
	}
}
