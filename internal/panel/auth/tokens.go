package auth

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

const (
	TokenPrefix = "lemp_"
	// lastUsedEvery throttles last_used_at writes.
	lastUsedEvery = time.Minute

	ScopeRead  = "read"  // GET/HEAD only
	ScopeWrite = "write" // every method
)

// APIToken is a token's metadata; the secret is only returned by CreateToken.
type APIToken struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Scope      string     `json:"scope"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	Revoked    bool       `json:"revoked"`
	Expired    bool       `json:"expired"`
}

func unixPtr(n sql.NullInt64) *time.Time {
	if !n.Valid {
		return nil
	}
	t := time.Unix(n.Int64, 0).UTC()
	return &t
}

// CreateToken makes a token for userID; the plain value is returned once and only its sha256 is stored.
func (s *Service) CreateToken(userID int64, name, scope string, expires *time.Time) (string, *APIToken, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	plain := TokenPrefix + hex.EncodeToString(b)
	prefix := plain[:len(TokenPrefix)+8]
	now := s.now().Unix()
	var exp any
	if expires != nil {
		exp = expires.Unix()
	}
	res, err := s.db.Exec(`INSERT INTO api_tokens (user_id, name, prefix, token_hash, scope, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		userID, name, prefix, tokenHash(plain), scope, now, exp)
	if err != nil {
		return "", nil, err
	}
	id, _ := res.LastInsertId()
	t, err := s.token(userID, id)
	return plain, t, err
}

const tokenCols = `id, name, prefix, scope, created_at, last_used_at, expires_at, revoked_at`

func (s *Service) scanToken(r interface{ Scan(...any) error }) (*APIToken, error) {
	var t APIToken
	var created int64
	var used, exp, rev sql.NullInt64
	if err := r.Scan(&t.ID, &t.Name, &t.Prefix, &t.Scope, &created, &used, &exp, &rev); err != nil {
		return nil, err
	}
	t.CreatedAt, t.LastUsedAt, t.ExpiresAt = time.Unix(created, 0).UTC(), unixPtr(used), unixPtr(exp)
	t.Revoked = rev.Valid
	t.Expired = exp.Valid && exp.Int64 <= s.now().Unix()
	return &t, nil
}

func (s *Service) token(userID, id int64) (*APIToken, error) {
	t, err := s.scanToken(s.db.QueryRow(`SELECT `+tokenCols+` FROM api_tokens WHERE id = ? AND user_id = ?`, id, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return t, err
}

// ListTokens returns the user's tokens, newest first.
func (s *Service) ListTokens(userID int64) ([]*APIToken, error) {
	rows, err := s.db.Query(`SELECT `+tokenCols+` FROM api_tokens WHERE user_id = ? ORDER BY id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*APIToken{}
	for rows.Next() {
		t, err := s.scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeToken revokes one of the user's tokens (idempotent); ErrNotFound if it is not theirs.
func (s *Service) RevokeToken(userID, id int64) error {
	res, err := s.db.Exec(`UPDATE api_tokens SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ? AND user_id = ?`, s.now().Unix(), id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TokenAuth resolves a bearer token to its user. Unknown, revoked and expired tokens give ErrUnauthenticated.
func (s *Service) TokenAuth(plain string) (*User, *APIToken, error) {
	if !strings.HasPrefix(plain, TokenPrefix) {
		return nil, nil, ErrUnauthenticated
	}
	now := s.now().Unix()
	var u User
	var uid int64
	var id int64
	var used sql.NullInt64
	err := s.db.QueryRow(`SELECT t.id, t.last_used_at, u.id, u.username, u.must_change, u.totp_enabled,
		(SELECT COUNT(*) FROM passkeys p WHERE p.user_id = u.id) FROM api_tokens t
		JOIN users u ON u.id = t.user_id
		WHERE t.token_hash = ? AND t.revoked_at IS NULL AND (t.expires_at IS NULL OR t.expires_at > ?)`, tokenHash(plain), now).
		Scan(&id, &used, &uid, &u.Username, &u.MustChange, &u.TOTP, &u.PasskeyCount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrUnauthenticated
	} else if err != nil {
		return nil, nil, err
	}
	u.ID = uid
	if !used.Valid || used.Int64 <= now-int64(lastUsedEvery/time.Second) {
		s.db.Exec(`UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, now, id)
	}
	t, err := s.token(uid, id)
	return &u, t, err
}
