package auth

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/core/secrets"
	"meow/internal/panel/totp"
)

// newUser creates user "bob" (password "pw-pw-pw-pw") with a sealer.
func newUser(t *testing.T) (*Service, *time.Time, int64) {
	t.Helper()
	s, now := newSvc(t)
	s.UseSealer(&secrets.Sealer{Path: filepath.Join(t.TempDir(), "k")})
	h, _ := HashPassword("pw-pw-pw-pw")
	res, err := s.db.Exec(`INSERT INTO users (username, hash, created_at) VALUES ('bob', ?, 0)`, h)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return s, now, id
}

func enable(t *testing.T, s *Service, now *time.Time, id int64) ([]byte, []string) {
	t.Helper()
	secret, _, err := s.SetupTOTP(id)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := s.TOTPStatus(id); st.Enabled {
		t.Fatal("enabled before verification")
	}
	rc, err := s.EnableTOTP(id, totp.Code(secret, totp.Step(*now)))
	if err != nil || len(rc) != RecoveryCodes {
		t.Fatalf("enable: %v %v", rc, err)
	}
	*now = now.Add(time.Minute) // next steps
	return secret, rc
}

func TestSetupEnableAndSealedSecret(t *testing.T) {
	s, now, id := newUser(t)
	secret, _, _ := s.SetupTOTP(id)
	var raw []byte
	s.db.QueryRow(`SELECT totp_secret FROM users WHERE id = ?`, id).Scan(&raw)
	if len(raw) == 0 || strings.Contains(string(raw), string(secret)) {
		t.Error("secret not sealed")
	}
	if _, err := s.EnableTOTP(id, "000000"); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("bad code: %v", err)
	}
	rc, err := s.EnableTOTP(id, totp.Code(secret, totp.Step(*now)))
	if err != nil || len(rc) != 10 {
		t.Fatal(rc, err)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM recovery_codes WHERE code_hash = ?`, rc[0]).Scan(&n)
	if n != 0 {
		t.Error("recovery code stored in plain")
	}
	if st, _ := s.TOTPStatus(id); !st.Enabled || st.RecoveryRemaining != 10 {
		t.Errorf("status %+v", st)
	}
	if _, _, err := s.SetupTOTP(id); !errors.Is(err, ErrConflict) {
		t.Errorf("setup when enabled: %v", err)
	}
}

func TestLoginWithTOTP(t *testing.T) {
	s, now, id := newUser(t)
	secret, _ := enable(t, s, now, id)
	tok, u, err := login(s, "bob", "1.1.1.1", "pw-pw-pw-pw")
	if !errors.Is(err, errMFARequired) || tok != "" || u == nil {
		t.Fatalf("login: %q %v %v", tok, u, err)
	}
	var sessions int
	s.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&sessions)
	if sessions != 0 {
		t.Fatal("session before second factor")
	}
	mt, _ := s.IssueMFAToken(u.ID)
	if _, _, err := s.CompleteMFA(mt, "1.1.1.1", "000000", ""); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("wrong code: %v", err)
	}
	code := totp.Code(secret, totp.Step(*now))
	tok, _, err = s.CompleteMFA(mt, "1.1.1.1", code, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(tok); err != nil {
		t.Error(err)
	}
	// token is single use
	if _, _, err := s.CompleteMFA(mt, "1.1.1.1", totp.Code(secret, totp.Step(*now)+1), ""); !errors.Is(err, ErrInvalidMFAToken) {
		t.Errorf("reused mfa token: %v", err)
	}
	// replay: same code in a fresh login is rejected
	mt2, _ := s.IssueMFAToken(u.ID)
	if _, _, err := s.CompleteMFA(mt2, "1.1.1.1", code, ""); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("replayed code: %v", err)
	}
	// but the next step works (window +1)
	if _, _, err := s.CompleteMFA(mt2, "1.1.1.1", totp.Code(secret, totp.Step(*now)+1), ""); err != nil {
		t.Errorf("next step: %v", err)
	}
}

func TestMFAExpiry(t *testing.T) {
	s, now, id := newUser(t)
	enable(t, s, now, id)
	mt, _ := s.IssueMFAToken(id)
	*now = now.Add(MFATokenTTL + time.Second)
	if _, _, err := s.CompleteMFA(mt, "ip", "123456", ""); !errors.Is(err, ErrInvalidMFAToken) {
		t.Errorf("expired: %v", err)
	}
}

func TestRecoveryCodeSingleUse(t *testing.T) {
	s, now, id := newUser(t)
	_, rc := enable(t, s, now, id)
	mt, _ := s.IssueMFAToken(id)
	if _, _, err := s.CompleteMFA(mt, "ip", "", strings.ToUpper(rc[0])); err != nil {
		t.Fatal(err)
	}
	mt, _ = s.IssueMFAToken(id)
	if _, _, err := s.CompleteMFA(mt, "ip", "", rc[0]); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("reused recovery code: %v", err)
	}
	if st, _ := s.TOTPStatus(id); st.RecoveryRemaining != 9 {
		t.Errorf("remaining %d", st.RecoveryRemaining)
	}
}

func TestCodeFailuresLockOut(t *testing.T) {
	s, now, id := newUser(t)
	enable(t, s, now, id)
	for i := 0; i < 5; i++ {
		if _, _, err := login(s, "bob", "ip", "pw-pw-pw-pw"); !errors.Is(err, errMFARequired) {
			t.Fatalf("login %d: %v", i, err)
		}
		mt, _ := s.IssueMFAToken(id)
		if _, _, err := s.CompleteMFA(mt, "ip", "000000", ""); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("code %d: %v", i, err)
		}
	}
	// the password step does not reset the counter: now locked
	if _, _, err := login(s, "bob", "ip", "pw-pw-pw-pw"); !errors.Is(err, ErrLocked) {
		t.Errorf("want lock, got %v", err)
	}
}

func TestDisableAndRegenerate(t *testing.T) {
	s, now, id := newUser(t)
	secret, rc := enable(t, s, now, id)
	if _, err := s.RegenerateRecovery(id, "ip", "000000"); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("regen bad code: %v", err)
	}
	rc2, err := s.RegenerateRecovery(id, "ip", totp.Code(secret, totp.Step(*now)))
	if err != nil || rc2[0] == rc[0] {
		t.Fatal(rc2, err)
	}
	*now = now.Add(time.Minute)
	if err := s.DisableTOTP(id, "ip", "wrong", totp.Code(secret, totp.Step(*now))); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("disable bad pw: %v", err)
	}
	if err := s.DisableTOTP(id, "ip", "pw-pw-pw-pw", rc2[0]); err != nil { // recovery code accepted
		t.Fatal(err)
	}
	if st, _ := s.TOTPStatus(id); st.Enabled || st.RecoveryRemaining != 0 {
		t.Errorf("status %+v", st)
	}
	if tok, _, err := login(s, "bob", "ip2", "pw-pw-pw-pw"); err != nil || tok == "" {
		t.Errorf("plain login after disable: %v", err)
	}
}

func TestSessionsList(t *testing.T) {
	s, _, id := newUser(t)
	a, _, _ := login(s, "bob", "1.1.1.1", "pw-pw-pw-pw")
	login(s, "bob", "2.2.2.2", "pw-pw-pw-pw")
	l, _ := s.Sessions(id, a)
	if len(l) != 2 {
		t.Fatalf("%+v", l)
	}
	var cur, other SessionInfo
	for _, x := range l {
		if x.Current {
			cur = x
		} else {
			other = x
		}
	}
	if cur.IP != "1.1.1.1" || other.IP != "2.2.2.2" {
		t.Errorf("%+v %+v", cur, other)
	}
	if err := s.RevokeSession(id+1, other.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("other user's revoke: %v", err)
	}
	if err := s.RevokeSession(id, other.ID); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.Sessions(id, a); len(l) != 1 {
		t.Errorf("%+v", l)
	}
}

func TestAPITokens(t *testing.T) {
	s, now, id := newUser(t)
	plain, tk, err := s.CreateToken(id, "ci", ScopeRead, nil)
	if err != nil || !strings.HasPrefix(plain, "lemp_") || len(plain) != 5+64 || !strings.HasPrefix(plain, tk.Prefix) {
		t.Fatal(plain, tk, err)
	}
	var h string
	s.db.QueryRow(`SELECT token_hash FROM api_tokens`).Scan(&h)
	if h == plain || strings.Contains(h, plain[5:]) {
		t.Error("token stored in plain")
	}
	u, got, err := s.TokenAuth(plain)
	if err != nil || u.ID != id || got.ID != tk.ID {
		t.Fatal(u, got, err)
	}
	if _, _, err := s.TokenAuth(plain + "x"); !errors.Is(err, ErrUnauthenticated) {
		t.Error("bad token accepted")
	}
	// last_used throttled
	got, _ = s.token(id, tk.ID)
	first := got.LastUsedAt
	*now = now.Add(10 * time.Second)
	s.TokenAuth(plain)
	if got, _ = s.token(id, tk.ID); !got.LastUsedAt.Equal(*first) {
		t.Error("last_used not throttled")
	}
	*now = now.Add(2 * time.Minute)
	s.TokenAuth(plain)
	if got, _ = s.token(id, tk.ID); !got.LastUsedAt.After(*first) {
		t.Error("last_used not updated")
	}
	// expiry
	exp := now.Add(time.Hour)
	p2, _, _ := s.CreateToken(id, "short", ScopeWrite, &exp)
	*now = now.Add(2 * time.Hour)
	if _, _, err := s.TokenAuth(p2); !errors.Is(err, ErrUnauthenticated) {
		t.Error("expired token accepted")
	}
	// revoke
	if err := s.RevokeToken(id, tk.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TokenAuth(plain); !errors.Is(err, ErrUnauthenticated) {
		t.Error("revoked token accepted")
	}
	if err := s.RevokeToken(id+1, tk.ID); !errors.Is(err, ErrNotFound) {
		t.Error("revoked another user's token")
	}
	l, _ := s.ListTokens(id)
	if len(l) != 2 || !l[1].Revoked || !l[0].Expired {
		t.Errorf("%+v %+v", l[0], l[1])
	}
}

func TestTOTPLegacyFallback(t *testing.T) {
	s, _, id := newUser(t)
	want := []byte("legacy-totp-secret-bytes")
	sealed, err := s.sealer.Seal(want)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE users SET totp_secret = ?, totp_enabled = 1 WHERE id = ?`, sealed, id); err != nil {
		t.Fatal(err)
	}
	got, enabled, err := s.secret(id)
	if err != nil || !enabled || string(got) != string(want) {
		t.Fatalf("got=%q enabled=%v err=%v", got, enabled, err)
	}
}
