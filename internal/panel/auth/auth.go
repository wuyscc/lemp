// Package auth implements users, argon2id password hashing, sessions and login lockout.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"

	"meow/internal/core/paneladmin"
	"meow/internal/core/secrets"
)

const (
	SessionTTL  = 12 * time.Hour
	maxFailures = 5
	lockFor     = 15 * time.Minute

	argonTime, argonMem, argonThreads, argonKeyLen, saltLen = 1, 64 * 1024, 4, 32, 16
)

var (
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrUsernameTaken      = errors.New("username already taken")
	ErrLocked             = errors.New("too many failed attempts")
	ErrUnauthenticated    = errors.New("unauthenticated")
	ErrMFARequired        = errors.New("second factor required")
	ErrInvalidCode        = errors.New("invalid code")
	ErrInvalidMFAToken    = errors.New("invalid or expired mfa token")
	ErrNotFound           = errors.New("not found")
	ErrConflict           = errors.New("conflict")
	ErrNotEnabled         = errors.New("not enabled")
	ErrInvalidWebAuthn    = errors.New("invalid webauthn credential")
)

type User struct {
	ID           int64  `json:"id"`
	Username     string `json:"username"`
	MustChange   bool   `json:"must_change"`
	TOTP         bool   `json:"totp_enabled"`
	PasskeyCount int    `json:"passkey_count"`
	Role         Role   `json:"role"`
	Disabled     bool   `json:"disabled"`
}

type Service struct {
	db     *sql.DB
	now    func() time.Time
	sealer *secrets.Sealer
}

// UseSealer sets the sealer for TOTP secrets.
func (s *Service) UseSealer(x *secrets.Sealer) { s.sealer = x }

func New(db *sql.DB) *Service { return &Service{db: db, now: time.Now} }

func HashPassword(pw string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	k := argon2.IDKey([]byte(pw), salt, argonTime, argonMem, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMem, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(k)), nil
}

func VerifyPassword(hash, pw string) bool {
	p := strings.Split(hash, "$") // "", argon2id, v=, m=,t=,p=, salt, key
	if len(p) != 6 || p[1] != "argon2id" {
		return false
	}
	var m, t uint32
	var th uint8
	if _, err := fmt.Sscanf(p[3], "m=%d,t=%d,p=%d", &m, &t, &th); err != nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(p[4])
	want, err2 := base64.RawStdEncoding.DecodeString(p[5])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	got := argon2.IDKey([]byte(pw), salt, t, m, th, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func randToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func tokenHash(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// EnsureAdmin creates the first admin (must_change set) when no users exist and prints the
// generated password once to w. It does nothing if any user exists.
func (s *Service) EnsureAdmin(w io.Writer) error {
	return s.EnsureAdminWith(w, "admin", "", true)
}

// EnsureAdminWith creates the first admin user when no users exist. If username
// is empty it defaults to "admin". If password is empty a random password is
// generated and must_change is forced to true. When w is non-nil it writes the
// created credentials once to w. It does nothing if any user exists.
func (s *Service) EnsureAdminWith(w io.Writer, username, password string, mustChange bool) error {
	result, err := s.InitializeAdmin(username, password, mustChange)
	if err == nil && w != nil && result.Created {
		shown := password
		if result.Password != "" {
			shown = result.Password
		}
		_, err = fmt.Fprintf(w, "first-run admin created: username %s password %s\n", result.Username, shown)
	}
	return err
}

// InitializeAdmin creates an administrator only if no accounts exist. It
// returns a generated password only for a newly created account.
func (s *Service) InitializeAdmin(username, password string, mustChange bool) (paneladmin.SetupResult, error) {
	var result paneladmin.SetupResult
	exists, err := s.HasUsers()
	if err != nil || exists {
		return result, err
	}
	if username == "" {
		username = "admin"
	}
	pw := password
	if pw == "" {
		pw, err = randToken(18)
		if err != nil {
			return result, err
		}
		mustChange = true
	}
	h, err := HashPassword(pw)
	if err != nil {
		return result, err
	}
	row, err := s.db.Exec(`INSERT INTO users (username, hash, must_change, created_at)
		SELECT ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM users)`, username, h, mustChange, s.now().Unix())
	if err != nil {
		return result, err
	}
	n, err := row.RowsAffected()
	if err != nil || n == 0 {
		return result, err
	}
	result.Created, result.Username = true, username
	if password == "" {
		result.Password = pw
	}
	return result, nil
}

// HasUsers reports whether the local panel database has any accounts.
func (s *Service) HasUsers() (bool, error) {
	// A constant or rowid-only query can trigger a table read without a schema name in SQLite's authorizer.
	var username string
	err := s.db.QueryRow(`SELECT username FROM users LIMIT 1`).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// locked reports whether key is locked out.
func (s *Service) locked(key string, now int64) bool {
	var locked int64
	s.db.QueryRow(`SELECT locked_until FROM login_failures WHERE key = ?`, key).Scan(&locked)
	return locked > now
}

// fail counts a failed attempt for key ("ip|username") and locks it after maxFailures.
// A lock that has expired restarts the count. The attempt also counts towards
// the key's IP login ban (failIP).
func (s *Service) fail(key string, now int64) error {
	ip, _, _ := strings.Cut(key, "|") // an IP never contains '|'
	if err := s.failIP(ip, now); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO login_failures (key, count, locked_until) VALUES (?, 1, 0)
		ON CONFLICT(key) DO UPDATE SET
			count = CASE WHEN locked_until > 0 THEN 1 ELSE count + 1 END,
			locked_until = CASE WHEN locked_until = 0 AND count + 1 >= ? THEN ? ELSE 0 END`,
		key, maxFailures, now+int64(lockFor/time.Second))
	return err
}

type sqlExecutor interface {
	Exec(string, ...any) (sql.Result, error)
}

func newSession(exec sqlExecutor, userID int64, ip string, now int64, verifiedHash string) (string, error) {
	tok, err := randToken(32)
	if err != nil {
		return "", err
	}
	result, err := exec.Exec(`INSERT INTO sessions (token_hash, user_id, expires_at, created_at, ip)
		SELECT ?, id, ?, ?, ? FROM users WHERE id = ? AND disabled = 0 AND (? = '' OR hash = ?)`,
		tokenHash(tok), now+int64(SessionTTL/time.Second), now, ip, userID, verifiedHash, verifiedHash)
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

// LoginResult is the outcome of a password authentication attempt.
// When MFARequired is true, MFAToken and MFAMethods are populated and SessionToken is empty.
type LoginResult struct {
	SessionToken string
	User         *User
	MFARequired  bool
	MFAToken     string
	MFAMethods   []string
}

func (s *Service) verifyLogin(username, ip, pw string) (*User, string, int64, string, error) {
	key := ip + "|" + username
	now := s.now().Unix()
	if s.locked(key, now) {
		return nil, key, now, "", ErrLocked
	}
	var u User
	var hash string
	err := s.db.QueryRow(`SELECT u.hash, `+userColumns+` FROM users u WHERE u.username = ? AND u.disabled = 0`, username).
		Scan(append([]any{&hash}, u.scanDest()...)...)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, key, now, "", err
	}
	if err != nil || !VerifyPassword(hash, pw) {
		if err := s.fail(key, now); err != nil {
			return nil, key, now, "", err
		}
		return nil, key, now, "", ErrInvalidCredentials
	}
	return &u, key, now, hash, nil
}

// Authenticate verifies credentials and returns a structured LoginResult containing either
// a new session token and user, or an MFA challenge token and available MFA methods.
func (s *Service) Authenticate(username, ip, pw string) (LoginResult, error) {
	u, key, now, hash, err := s.verifyLogin(username, ip, pw)
	if err != nil {
		return LoginResult{}, err
	}
	if u.TOTP || u.PasskeyCount > 0 {
		mt, err := s.issueMFAToken(u.ID, hash)
		if err != nil {
			return LoginResult{}, err
		}
		return LoginResult{
			User:        u,
			MFARequired: true,
			MFAToken:    mt,
			MFAMethods:  mfaMethodsList(u.TOTP, u.PasskeyCount),
		}, nil
	}
	s.db.Exec(`DELETE FROM login_failures WHERE key = ?`, key)
	s.clearIPFailures(s.db, ip)
	tok, err := newSession(s.db, u.ID, ip, now, hash)
	if err != nil {
		return LoginResult{}, err
	}
	return LoginResult{SessionToken: tok, User: u}, nil
}

// Login verifies credentials and returns a new session token. Lockout is tracked per ip+username.
// If the user has 2FA enabled it returns the user and ErrMFARequired instead (no session, and the
// failure counter is kept so code guesses still count towards the lockout; see CompleteMFA).
func (s *Service) Login(username, ip, pw string) (string, *User, error) {
	u, key, now, hash, err := s.verifyLogin(username, ip, pw)
	if err != nil {
		return "", nil, err
	}
	if u.TOTP || u.PasskeyCount > 0 {
		return "", u, ErrMFARequired
	}
	s.db.Exec(`DELETE FROM login_failures WHERE key = ?`, key)
	s.clearIPFailures(s.db, ip)
	tok, err := newSession(s.db, u.ID, ip, now, hash)
	if err != nil {
		return "", nil, err
	}
	return tok, u, nil
}

// Session returns the user for a live session token, or ErrUnauthenticated.
func (s *Service) Session(tok string) (*User, error) {
	now := s.now().Unix()
	s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, now)
	var u User
	err := s.db.QueryRow(`SELECT `+userColumns+` FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ? AND u.disabled = 0`, tokenHash(tok), now).Scan(u.scanDest()...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthenticated
	}
	return &u, err
}

func (s *Service) Logout(tok string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, tokenHash(tok))
	return err
}

// ChangePassword sets a new password after checking the current one, clears must_change and
// revokes the user's other sessions (keepToken stays valid).
func (s *Service) ChangePassword(userID int64, keepToken, current, next string) error {
	var hash string
	if err := s.db.QueryRow(`SELECT hash FROM users WHERE id = ?`, userID).Scan(&hash); err != nil {
		return err
	}
	if !VerifyPassword(hash, current) {
		return ErrInvalidCredentials
	}
	h, err := HashPassword(next)
	if err != nil {
		return err
	}
	if _, err = s.db.Exec(`UPDATE users SET hash = ?, must_change = 0 WHERE id = ?`, h, userID); err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM sessions WHERE user_id = ? AND token_hash != ?`, userID, tokenHash(keepToken))
	return err
}

// ChangeUsername updates a user's login name after verifying their current password.
func (s *Service) ChangeUsername(userID int64, current, next string) error {
	var hash string
	if err := s.db.QueryRow(`SELECT hash FROM users WHERE id = ?`, userID).Scan(&hash); err != nil {
		return err
	}
	if !VerifyPassword(hash, current) {
		return ErrInvalidCredentials
	}
	var taken int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE username = ? AND id != ?`, next, userID).Scan(&taken); err != nil {
		return err
	}
	if taken > 0 {
		return ErrUsernameTaken
	}
	_, err := s.db.Exec(`UPDATE users SET username = ? WHERE id = ?`, next, userID)
	return err
}
