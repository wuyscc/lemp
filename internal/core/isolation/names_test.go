package isolation

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"testing"
)

func TestDefaultUser(t *testing.T) {
	if got := DefaultUser("a.example.com"); got != "s_a_example_com" {
		t.Errorf("DefaultUser = %q, want s_a_example_com", got)
	}
	long := strings.Repeat("a", 36) + ".com" // 40 characters
	got := DefaultUser(long)
	if len(got) != 32 || got != HashedUser(long) {
		t.Errorf("DefaultUser(40 chars) = %q (%d), want the 32-char HashedUser %q", got, len(got), HashedUser(long))
	}
}

func TestHashedUser(t *testing.T) {
	sum := sha256.Sum256([]byte("a-b.com"))
	if got, want := HashedUser("a-b.com"), "s_a_b_com_"+hex.EncodeToString(sum[:])[:6]; got != want {
		t.Errorf("HashedUser = %q, want %q", got, want)
	}
	if HashedUser("a-b.com") == HashedUser("a.b.com") {
		t.Error("domains differing only in punctuation share a hashed name")
	}
	long := "abcdefghij.klmnopqrst.uvwxyz.example.com"
	if got := HashedUser(long); !strings.HasPrefix(got, "s_abcdefghij_klmnopqrst_u_") || len(got) != 32 {
		t.Errorf("HashedUser(long) = %q, want s_, 23 of the slug, _, 6 hex", got)
	}
}

func TestValidUser(t *testing.T) {
	for _, ok := range []string{"shop", "abc", "s_a_example_com", "my-site_2", strings.Repeat("a", 32)} {
		if !ValidUser(ok) {
			t.Errorf("ValidUser(%q) = false", ok)
		}
	}
	for _, bad := range []string{
		"", "ab", "Root", "root", "nginx", "mysql", "www-data", "meow", "meow-x", "meow-web",
		"systemd-x", "site_shop", "site_a_example_com", "1abc", "_abc", "-abc", "a.b", "shop\n", "a b", strings.Repeat("a", 33),
	} {
		if ValidUser(bad) {
			t.Errorf("ValidUser(%q) = true", bad)
		}
	}
}

func TestNewID(t *testing.T) {
	a, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`^[0-9a-f]{8}$`)
	if !re.MatchString(a) || !re.MatchString(b) || a == b {
		t.Errorf("NewID = %q, %q, want two different 8-hex ids", a, b)
	}
}
