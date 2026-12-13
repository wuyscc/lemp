package auth

import (
	"context"
	"errors"
	"testing"
)

func TestResetPasswordRevokesSessionsAndPreservesSecondFactor(t *testing.T) {
	s, _ := newSvc(t)
	seed(t, s)
	session, user, err := login(s, "bob", "ip", "secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE users SET totp_enabled = 1 WHERE id = ?", user.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ResetPassword(context.Background(), "bob", "reset-password-123"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(session); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("old session survived reset: %v", err)
	}
	if _, err := s.Authenticate("bob", "ip", "secret-pass"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("old password survived reset: %v", err)
	}
	res, err := s.Authenticate("bob", "ip", "reset-password-123")
	if err != nil || !res.MFARequired {
		t.Fatalf("new password did not require second factor: %+v, %v", res, err)
	}
	if err := s.ResetPassword(context.Background(), "missing", "reset-password-123"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing user reset: %v", err)
	}
}

func TestPasswordResetRejectsInFlightOldLogin(t *testing.T) {
	s, _ := newSvc(t)
	seed(t, s)
	// The password was checked (hash read) before the reset below.
	user, err := s.Lookup("bob")
	if err != nil {
		t.Fatal(err)
	}
	var hash string
	if err := s.db.QueryRow(`SELECT hash FROM users WHERE id = ?`, user.ID).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	now := s.now().Unix()
	challenge, err := s.IssueMFAToken(user.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = s.completeMFA(challenge, "ip", func(_ *User, _ int64) error {
		return s.ResetPassword(context.Background(), "bob", "reset-password-123")
	})
	if !errors.Is(err, ErrInvalidMFAToken) {
		t.Fatalf("revoked challenge finished after reset: %v", err)
	}

	if _, err := newSession(s.db, user.ID, "ip", now, hash); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("stale password opened a session: %v", err)
	}
	if _, err := s.issueMFAToken(user.ID, hash); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("stale password started an MFA challenge: %v", err)
	}
}
