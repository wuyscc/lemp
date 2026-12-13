package auth

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"meow/internal/core/paneladmin"
)

var (
	// ErrLastAdmin refuses a change that would leave no enabled admin.
	ErrLastAdmin = errors.New("the panel needs at least one enabled admin")
	// ErrOwnAccount refuses deleting or disabling the acting user's own account.
	ErrOwnAccount = errors.New("not allowed on your own account")
	// ErrInvalidRole is returned for a role that is not admin, operator or viewer.
	ErrInvalidRole = errors.New("invalid role")
)

// ManagedUser is a user as the user management list shows it.
type ManagedUser struct {
	User
	CreatedAt time.Time `json:"created_at"`
}

// otherEnabledAdmin is true when an enabled admin other than the user with id ?
// exists. Every change that can remove an admin is a single statement guarded
// by it, so two admins demoting each other at once cannot both succeed.
const otherEnabledAdmin = `EXISTS (SELECT 1 FROM users o WHERE o.id != ? AND o.role = 'admin' AND o.disabled = 0)`

// ListUsers returns every panel user, oldest first.
func (s *Service) ListUsers() ([]ManagedUser, error) {
	rows, err := s.db.Query(`SELECT u.created_at, ` + userColumns + ` FROM users u ORDER BY u.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ManagedUser{}
	for rows.Next() {
		var m ManagedUser
		var created int64
		if err := rows.Scan(append([]any{&created}, m.scanDest()...)...); err != nil {
			return nil, err
		}
		m.CreatedAt = time.Unix(created, 0).UTC()
		out = append(out, m)
	}
	return out, rows.Err()
}

// User returns one user by id, or ErrNotFound.
func (s *Service) User(id int64) (*ManagedUser, error) {
	var m ManagedUser
	var created int64
	err := s.db.QueryRow(`SELECT u.created_at, `+userColumns+` FROM users u WHERE u.id = ?`, id).
		Scan(append([]any{&created}, m.scanDest()...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	m.CreatedAt = time.Unix(created, 0).UTC()
	return &m, nil
}

// CreateUser adds a user who must change the password at first login. An
// empty password generates one, which is returned.
func (s *Service) CreateUser(username, password string, role Role) (u *ManagedUser, generated string, err error) {
	if !role.Valid() {
		return nil, "", ErrInvalidRole
	}
	if password == "" {
		if generated, err = randToken(18); err != nil {
			return nil, "", err
		}
		password = generated
	}
	if err := paneladmin.ValidatePassword(password); err != nil {
		return nil, "", err
	}
	h, err := HashPassword(password)
	if err != nil {
		return nil, "", err
	}
	res, err := s.db.Exec(`INSERT INTO users (username, hash, must_change, created_at, role)
		SELECT ?, ?, 1, ?, ? WHERE NOT EXISTS (SELECT 1 FROM users WHERE username = ?)`,
		username, h, s.now().Unix(), string(role), username)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, "", ErrUsernameTaken
		}
		return nil, "", err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, "", ErrUsernameTaken
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, "", err
	}
	u, err = s.User(id)
	return u, generated, err
}

// guarded runs a single guarded statement on user id and, when it changed
// nothing, tells apart a missing user from a refused change.
func (s *Service) guarded(id int64, refused error, query string, args ...any) error {
	res, err := s.db.Exec(query, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	if _, err := s.User(id); err != nil {
		return err
	}
	return refused
}

// SetRole changes a user's role. Demoting the last enabled admin is refused.
func (s *Service) SetRole(id int64, role Role) error {
	if !role.Valid() {
		return ErrInvalidRole
	}
	return s.guarded(id, ErrLastAdmin, `UPDATE users SET role = ? WHERE id = ?
		AND (? = 'admin' OR role != 'admin' OR disabled = 1 OR `+otherEnabledAdmin+`)`,
		string(role), id, string(role), id)
}

// SetDisabled disables or re-enables a user. Disabling ends the user's
// sessions and login challenges and revokes their API tokens; re-enabling
// does not bring the tokens back. Neither the acting user nor the last
// enabled admin can be disabled.
func (s *Service) SetDisabled(ctx context.Context, actorID, id int64, disabled bool) error {
	if !disabled {
		return s.guarded(id, nil, `UPDATE users SET disabled = 0 WHERE id = ?`, id)
	}
	if actorID == id {
		return ErrOwnAccount
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE users SET disabled = 1 WHERE id = ?
		AND (role != 'admin' OR disabled = 1 OR `+otherEnabledAdmin+`)`, id, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		tx.Rollback()
		if _, err := s.User(id); err != nil {
			return err
		}
		return ErrLastAdmin
	}
	for _, q := range []string{
		`DELETE FROM sessions WHERE user_id = ?`,
		`DELETE FROM mfa_tokens WHERE user_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`,
		s.now().Unix(), id); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteUser removes a user with their sessions, tokens and second factors.
// Sites they owned fall back to admins only. Neither the acting user nor the
// last enabled admin can be deleted.
func (s *Service) DeleteUser(actorID, id int64) error {
	if actorID == id {
		return ErrOwnAccount
	}
	return s.guarded(id, ErrLastAdmin, `DELETE FROM users WHERE id = ?
		AND (role != 'admin' OR disabled = 1 OR `+otherEnabledAdmin+`)`, id, id)
}

// ResetUserPassword sets a new password for another user, who must change it
// at the next login. An empty password generates one, which is returned.
// Their sessions and login challenges end; second factors and API tokens stay.
func (s *Service) ResetUserPassword(ctx context.Context, actorID, id int64, password string) (generated string, err error) {
	if actorID == id {
		return "", ErrOwnAccount
	}
	u, err := s.User(id)
	if err != nil {
		return "", err
	}
	if password == "" {
		if generated, err = randToken(18); err != nil {
			return "", err
		}
		password = generated
	}
	if err := s.setPassword(ctx, u.Username, password, true); err != nil {
		return "", err
	}
	return generated, nil
}
