package auth

import (
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"errors"
	"strings"
	"time"

	"meow/internal/panel/totp"
)

const (
	MFATokenTTL   = 5 * time.Minute
	RecoveryCodes = 10
)

var recoveryEnc = base32.StdEncoding.WithPadding(base32.NoPadding)

// IssueMFAToken returns a single-use token that, with a valid second factor,
// completes the login of userID (see CompleteMFA).
func (s *Service) IssueMFAToken(userID int64) (string, error) {
	return s.issueMFAToken(userID, "")
}

// A password reset that races with login must not leave a challenge for the old hash.
func (s *Service) issueMFAToken(userID int64, verifiedHash string) (string, error) {
	tok, err := randToken(32)
	if err != nil {
		return "", err
	}
	now := s.now().Unix()
	s.db.Exec(`DELETE FROM mfa_tokens WHERE expires_at <= ?`, now)
	result, err := s.db.Exec(`INSERT INTO mfa_tokens (token_hash, user_id, expires_at)
		SELECT ?, id, ? FROM users WHERE id = ? AND (? = '' OR hash = ?)`,
		tokenHash(tok), now+int64(MFATokenTTL/time.Second), userID, verifiedHash, verifiedHash)
	if err != nil {
		return "", err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", ErrInvalidCredentials
	}
	return tok, nil
}

// completeMFA runs the shared MFA-completion flow: validates mfaToken, enforces ip|username
// lockout, invokes verify, records failures on ErrInvalidCode/ErrInvalidWebAuthn, and on
// success consumes the MFA token, clears failures, and issues a new session.
func (s *Service) completeMFA(mfaToken, ip string, verify func(u *User, now int64) error) (string, *User, error) {
	now := s.now().Unix()
	var u User
	err := s.db.QueryRow(`SELECT u.id, u.username, u.must_change, u.totp_enabled,
		(SELECT COUNT(*) FROM passkeys p WHERE p.user_id = u.id) FROM mfa_tokens m JOIN users u ON u.id = m.user_id
		WHERE m.token_hash = ? AND m.expires_at > ?`, tokenHash(mfaToken), now).Scan(&u.ID, &u.Username, &u.MustChange, &u.TOTP, &u.PasskeyCount)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrInvalidMFAToken
	} else if err != nil {
		return "", nil, err
	}
	key := ip + "|" + u.Username
	if s.locked(key, now) {
		return "", nil, ErrLocked
	}
	if err := verify(&u, now); err != nil {
		if errors.Is(err, ErrInvalidCode) || errors.Is(err, ErrInvalidWebAuthn) {
			if fErr := s.fail(key, now); fErr != nil {
				return "", nil, fErr
			}
		}
		return "", nil, err
	}
	// Consume the challenge and create the session together. A reset can
	// remove the challenge during factor verification.
	tx, err := s.db.Begin()
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback()
	consumed, err := tx.Exec(`DELETE FROM mfa_tokens WHERE token_hash = ? AND expires_at > ?`, tokenHash(mfaToken), s.now().Unix())
	if err != nil {
		return "", nil, err
	}
	n, err := consumed.RowsAffected()
	if err != nil {
		return "", nil, err
	}
	if n != 1 {
		return "", nil, ErrInvalidMFAToken
	}
	if _, err := tx.Exec(`DELETE FROM login_failures WHERE key = ?`, key); err != nil {
		return "", nil, err
	}
	tok, err := newSession(tx, u.ID, ip, now, "")
	if err != nil {
		return "", nil, err
	}
	if err := tx.Commit(); err != nil {
		return "", nil, err
	}
	return tok, &u, nil
}

// CompleteMFA finishes a login started with IssueMFAToken. Exactly one of code (TOTP) and
// recovery is used. Failures count towards the same ip+username lockout as password failures,
// and the token stays valid for another try until it expires or the lockout hits.
func (s *Service) CompleteMFA(mfaToken, ip, code, recovery string) (string, *User, error) {
	return s.completeMFA(mfaToken, ip, func(u *User, _ int64) error {
		ok, err := s.checkFactor(u.ID, code, recovery)
		if err != nil {
			return err
		}
		if !ok {
			return ErrInvalidCode
		}
		return nil
	})
}

// checkFactor verifies a TOTP code or a recovery code for an enabled user.
func (s *Service) checkFactor(userID int64, code, recovery string) (bool, error) {
	if code != "" {
		return s.checkTOTP(userID, code, true)
	}
	if recovery != "" {
		return s.useRecovery(userID, recovery)
	}
	return false, nil
}

func (s *Service) secret(userID int64) (secret []byte, enabled bool, err error) {
	var sealed []byte
	if err = s.db.QueryRow(`SELECT totp_secret, totp_enabled FROM users WHERE id = ?`, userID).Scan(&sealed, &enabled); err != nil {
		return nil, false, err
	}
	if len(sealed) == 0 || s.sealer == nil {
		return nil, enabled, nil
	}
	secret, err = s.sealer.OpenCtxOrLegacy("totp", sealed)
	return secret, enabled, err
}

// checkTOTP verifies code against the user's secret. A step is accepted once: the stored last
// step only moves forward, atomically, so a replayed or concurrent reuse fails.
func (s *Service) checkTOTP(userID int64, code string, wantEnabled bool) (bool, error) {
	secret, enabled, err := s.secret(userID)
	if err != nil {
		return false, err
	}
	if secret == nil || enabled != wantEnabled {
		return false, nil
	}
	step, ok := totp.Verify(secret, code, s.now())
	if !ok {
		return false, nil
	}
	res, err := s.db.Exec(`UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_last_step < ?`, step, userID, step)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func recoveryHash(code string) string {
	code = strings.ToLower(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
	return tokenHash(code)
}

func (s *Service) useRecovery(userID int64, code string) (bool, error) {
	res, err := s.db.Exec(`UPDATE recovery_codes SET used_at = ? WHERE user_id = ? AND code_hash = ? AND used_at IS NULL`,
		s.now().Unix(), userID, recoveryHash(code))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// newRecoveryCodes replaces the user's recovery codes and returns the plain codes (xxxx-xxxx-xxxx-xxxx).
func (s *Service) newRecoveryCodes(userID int64) ([]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
		return nil, err
	}
	out := make([]string, RecoveryCodes)
	for i := range out {
		b := make([]byte, 10) // 80 bits
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		c := strings.ToLower(recoveryEnc.EncodeToString(b)) // 16 chars
		out[i] = c[0:4] + "-" + c[4:8] + "-" + c[8:12] + "-" + c[12:16]
		if _, err := tx.Exec(`INSERT INTO recovery_codes (user_id, code_hash) VALUES (?, ?)`, userID, recoveryHash(out[i])); err != nil {
			return nil, err
		}
	}
	return out, tx.Commit()
}

// TOTPStatus is the 2FA state shown to the user.
type TOTPStatus struct {
	Enabled           bool `json:"enabled"`
	RecoveryRemaining int  `json:"recovery_remaining"`
}

func (s *Service) TOTPStatus(userID int64) (TOTPStatus, error) {
	var st TOTPStatus
	if err := s.db.QueryRow(`SELECT totp_enabled FROM users WHERE id = ?`, userID).Scan(&st.Enabled); err != nil {
		return st, err
	}
	err := s.db.QueryRow(`SELECT COUNT(*) FROM recovery_codes WHERE user_id = ? AND used_at IS NULL`, userID).Scan(&st.RecoveryRemaining)
	return st, err
}

// SetupTOTP stores a new pending secret (sealed) and returns it. ErrConflict if 2FA is already enabled.
func (s *Service) SetupTOTP(userID int64) ([]byte, string, error) {
	var enabled bool
	var username string
	if err := s.db.QueryRow(`SELECT totp_enabled, username FROM users WHERE id = ?`, userID).Scan(&enabled, &username); err != nil {
		return nil, "", err
	}
	if enabled {
		return nil, "", ErrConflict
	}
	if s.sealer == nil {
		return nil, "", errors.New("auth: no sealer")
	}
	secret, err := totp.NewSecret()
	if err != nil {
		return nil, "", err
	}
	sealed, err := s.sealer.SealCtx("totp", secret)
	if err != nil {
		return nil, "", err
	}
	_, err = s.db.Exec(`UPDATE users SET totp_secret = ?, totp_last_step = 0 WHERE id = ?`, sealed, userID)
	return secret, username, err
}

// EnableTOTP activates 2FA when code matches the pending secret and returns the recovery codes
// (the only time they are visible).
func (s *Service) EnableTOTP(userID int64, code string) ([]string, error) {
	ok, err := s.checkTOTP(userID, code, false)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrInvalidCode
	}
	if _, err := s.db.Exec(`UPDATE users SET totp_enabled = 1 WHERE id = ?`, userID); err != nil {
		return nil, err
	}
	return s.newRecoveryCodes(userID)
}

// verifySensitive re-checks a user's password and second factor for a sensitive 2FA change,
// counting failures towards the ip+username lockout.
func (s *Service) verifySensitive(userID int64, ip, password, code string, recoveryOK bool) error {
	var username, hash string
	var totpEnabled bool
	if err := s.db.QueryRow(`SELECT username, hash, totp_enabled FROM users WHERE id = ?`, userID).Scan(&username, &hash, &totpEnabled); err != nil {
		return err
	}
	if !totpEnabled {
		return ErrNotEnabled
	}
	key := ip + "|" + username
	now := s.now().Unix()
	if s.locked(key, now) {
		return ErrLocked
	}
	if password != "" && !VerifyPassword(hash, password) {
		if err := s.fail(key, now); err != nil {
			return err
		}
		return ErrInvalidCredentials
	}
	var ok bool
	var err error
	if recoveryOK && !isTOTPShape(code) {
		ok, err = s.useRecovery(userID, code)
	} else {
		ok, err = s.checkTOTP(userID, code, true)
	}
	if err != nil {
		return err
	}
	if !ok {
		if err := s.fail(key, now); err != nil {
			return err
		}
		return ErrInvalidCode
	}
	s.db.Exec(`DELETE FROM login_failures WHERE key = ?`, key)
	return nil
}

func isTOTPShape(code string) bool {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != totp.Digits {
		return false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// DisableTOTP turns 2FA off after checking the password and a TOTP or recovery code.
func (s *Service) DisableTOTP(userID int64, ip, password, code string) error {
	if err := s.verifySensitive(userID, ip, password, code, true); err != nil {
		return err
	}
	if _, err := s.db.Exec(`UPDATE users SET totp_enabled = 0, totp_secret = NULL, totp_last_step = 0 WHERE id = ?`, userID); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM recovery_codes WHERE user_id = ?`, userID)
	return err
}

// RegenerateRecovery replaces the recovery codes after checking a current TOTP code.
func (s *Service) RegenerateRecovery(userID int64, ip, code string) ([]string, error) {
	if err := s.verifySensitive(userID, ip, "", code, false); err != nil {
		return nil, err
	}
	return s.newRecoveryCodes(userID)
}

// Lookup returns the user named username, or ErrNotFound.
func (s *Service) Lookup(username string) (*User, error) {
	var u User
	err := s.db.QueryRow(`SELECT id, username, must_change, totp_enabled,
		(SELECT COUNT(*) FROM passkeys p WHERE p.user_id = users.id) FROM users WHERE username = ?`, username).
		Scan(&u.ID, &u.Username, &u.MustChange, &u.TOTP, &u.PasskeyCount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &u, err
}
