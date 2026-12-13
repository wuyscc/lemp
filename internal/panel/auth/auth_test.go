package auth

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/panel/store"
)

func newSvc(t *testing.T) (*Service, *time.Time) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Unix(1_700_000_000, 0)
	s := New(db)
	s.now = func() time.Time { return now }
	return s, &now
}

// errMFARequired is what login returns for a user with a second factor.
var errMFARequired = errors.New("second factor required")

// login is a password login through Authenticate that returns the session
// token, or the user and errMFARequired when a second factor is needed.
func login(s *Service, username, ip, pw string) (string, *User, error) {
	res, err := s.Authenticate(username, ip, pw)
	if err != nil {
		return "", nil, err
	}
	if res.MFARequired {
		return "", res.User, errMFARequired
	}
	return res.SessionToken, res.User, nil
}

func TestHashVerify(t *testing.T) {
	h, err := HashPassword("correct horse")
	if err != nil || !strings.HasPrefix(h, "$argon2id$") {
		t.Fatal(h, err)
	}
	if !VerifyPassword(h, "correct horse") || VerifyPassword(h, "wrong") || VerifyPassword("garbage", "x") {
		t.Error("verify mismatch")
	}
	h2, _ := HashPassword("correct horse")
	if h == h2 {
		t.Error("salt not random")
	}
}

func TestEnsureAdminOnce(t *testing.T) {
	s, _ := newSvc(t)
	var out bytes.Buffer
	if err := s.EnsureAdmin(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "admin") {
		t.Fatalf("no credentials printed: %q", out.String())
	}
	pw := strings.TrimSpace(out.String()[strings.LastIndex(out.String(), " ")+1:])
	_, u, err := login(s, "admin", "1.1.1.1", pw)
	if err != nil || !u.MustChange {
		t.Fatalf("login with printed password: %v %+v", err, u)
	}
	out.Reset()
	s.EnsureAdmin(&out)
	if out.Len() != 0 {
		t.Error("second run printed credentials")
	}
}

func TestEnsureAdminWith(t *testing.T) {
	t.Run("custom username and password without must_change", func(t *testing.T) {
		s, _ := newSvc(t)
		if err := s.EnsureAdminWith(nil, "alice", "s3cr3t-pass", false); err != nil {
			t.Fatal(err)
		}
		_, u, err := login(s, "alice", "1.1.1.1", "s3cr3t-pass")
		if err != nil {
			t.Fatalf("login failed: %v", err)
		}
		if u.Username != "alice" || u.MustChange {
			t.Fatalf("unexpected user: %+v", u)
		}
		// Subsequent call is a no-op.
		var out bytes.Buffer
		if err := s.EnsureAdminWith(&out, "bob", "other", false); err != nil {
			t.Fatal(err)
		}
		if out.Len() != 0 {
			t.Fatalf("expected no output on second run, got %q", out.String())
		}
		if _, _, err := login(s, "bob", "1.1.1.1", "other"); err != ErrInvalidCredentials {
			t.Fatalf("second user should not be created, got %v", err)
		}
	})

	t.Run("empty password generates random and forces must_change", func(t *testing.T) {
		s, _ := newSvc(t)
		var out bytes.Buffer
		if err := s.EnsureAdminWith(&out, "rootadmin", "", false); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "rootadmin") {
			t.Fatalf("expected username in output, got %q", out.String())
		}
		pw := strings.TrimSpace(out.String()[strings.LastIndex(out.String(), " ")+1:])
		_, u, err := login(s, "rootadmin", "1.1.1.1", pw)
		if err != nil || !u.MustChange {
			t.Fatalf("login with generated password: %v %+v", err, u)
		}
	})
}

func seed(t *testing.T, s *Service) {
	h, _ := HashPassword("secret-pass")
	if _, err := s.db.Exec(`INSERT INTO users (username, hash, created_at) VALUES ('bob', ?, 0)`, h); err != nil {
		t.Fatal(err)
	}
}

func TestSessionExpiryAndLogout(t *testing.T) {
	s, now := newSvc(t)
	seed(t, s)
	tok, _, err := login(s, "bob", "ip", "secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	var stored string
	s.db.QueryRow(`SELECT token_hash FROM sessions`).Scan(&stored)
	if stored == tok || stored == "" {
		t.Error("token not stored hashed")
	}
	*now = now.Add(12*time.Hour - time.Second)
	if _, err := s.Session(tok); err != nil {
		t.Errorf("session should be valid: %v", err)
	}
	*now = now.Add(2 * time.Second)
	if _, err := s.Session(tok); err != ErrUnauthenticated {
		t.Errorf("expired session: %v", err)
	}
	tok2, _, _ := login(s, "bob", "ip", "secret-pass")
	s.Logout(tok2)
	if _, err := s.Session(tok2); err != ErrUnauthenticated {
		t.Errorf("after logout: %v", err)
	}
}

func TestLockout(t *testing.T) {
	s, now := newSvc(t)
	seed(t, s)
	for i := 0; i < 5; i++ {
		if _, _, err := login(s, "bob", "ip", "bad"); err != ErrInvalidCredentials {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if _, _, err := login(s, "bob", "ip", "secret-pass"); err != ErrLocked {
		t.Errorf("correct password while locked: %v", err)
	}
	if _, _, err := login(s, "bob", "other-ip", "secret-pass"); err != nil {
		t.Errorf("other ip must not be locked: %v", err)
	}
	*now = now.Add(15*time.Minute + time.Second)
	if _, _, err := login(s, "bob", "ip", "secret-pass"); err != nil {
		t.Errorf("after lock expiry: %v", err)
	}
	// success cleared the counter
	for i := 0; i < 4; i++ {
		login(s, "bob", "ip", "bad")
	}
	if _, _, err := login(s, "bob", "ip", "secret-pass"); err != nil {
		t.Errorf("4 failures must not lock: %v", err)
	}
}

func TestChangePassword(t *testing.T) {
	s, _ := newSvc(t)
	var out bytes.Buffer
	s.EnsureAdmin(&out)
	pw := strings.TrimSpace(out.String()[strings.LastIndex(out.String(), " ")+1:])
	_, u, _ := login(s, "admin", "ip", pw)
	if err := s.ChangePassword(u.ID, "", "nope", "new-password-1"); err != ErrInvalidCredentials {
		t.Errorf("wrong current: %v", err)
	}
	if err := s.ChangePassword(u.ID, "", pw, "new-password-1"); err != nil {
		t.Fatal(err)
	}
	_, u, err := login(s, "admin", "ip", "new-password-1")
	if err != nil || u.MustChange {
		t.Errorf("after change: %v %+v", err, u)
	}
}

func TestChangePasswordRevokesOtherSessions(t *testing.T) {
	s, _ := newSvc(t)
	seed(t, s)
	cur, u, _ := login(s, "bob", "ip", "secret-pass")
	other, _, _ := login(s, "bob", "ip", "secret-pass")
	if err := s.ChangePassword(u.ID, cur, "secret-pass", "new-password-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(other); err != ErrUnauthenticated {
		t.Errorf("other session survived: %v", err)
	}
	if _, err := s.Session(cur); err != nil {
		t.Errorf("current session revoked: %v", err)
	}
}

func TestChangeUsername(t *testing.T) {
	s, _ := newSvc(t)
	seed(t, s)
	tok, u, err := login(s, "bob", "ip", "secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ChangeUsername(u.ID, "wrong", "alice"); err != ErrInvalidCredentials {
		t.Errorf("wrong current: %v", err)
	}
	if err := s.ChangeUsername(u.ID, "secret-pass", "alice"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Session(tok); err != nil || got.Username != "alice" {
		t.Errorf("session after rename: %v %+v", err, got)
	}
	if _, _, err := login(s, "bob", "ip", "secret-pass"); err != ErrInvalidCredentials {
		t.Errorf("old username still logs in: %v", err)
	}
	if _, u2, err := login(s, "alice", "ip", "secret-pass"); err != nil || u2.ID != u.ID {
		t.Errorf("new username login failed: %v %+v", err, u2)
	}
}

func TestAuthenticateAndNotEnabled(t *testing.T) {
	s, _ := newSvc(t)
	seed(t, s)

	res, err := s.Authenticate("bob", "1.1.1.1", "secret-pass")
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if res.MFARequired || res.SessionToken == "" || res.User == nil || res.User.Username != "bob" {
		t.Fatalf("unexpected Authenticate result: %+v", res)
	}
	if got, err := s.Session(res.SessionToken); err != nil || got.ID != res.User.ID {
		t.Errorf("session invalid: %v %+v", err, got)
	}

	if err := s.DisableTOTP(res.User.ID, "1.1.1.1", "secret-pass", "000000"); err != ErrNotEnabled {
		t.Errorf("DisableTOTP when not enabled: got %v, want ErrNotEnabled", err)
	}
	if _, err := s.RegenerateRecovery(res.User.ID, "1.1.1.1", "000000"); err != ErrNotEnabled {
		t.Errorf("RegenerateRecovery when not enabled: got %v, want ErrNotEnabled", err)
	}
}
