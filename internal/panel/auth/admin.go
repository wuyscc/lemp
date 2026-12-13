package auth

import (
	"context"

	"meow/internal/core/paneladmin"
)

// ResetPassword is the local administrator recovery path. It ends sessions and
// outstanding login challenges while preserving second factors and API tokens.
func (s *Service) ResetPassword(ctx context.Context, username, password string) error {
	return s.setPassword(ctx, username, password, false)
}

// setPassword replaces username's password and ends their sessions, login
// challenges and per-user lockouts. mustChange makes them pick a new one at
// the next login.
func (s *Service) setPassword(ctx context.Context, username, password string, mustChange bool) error {
	if err := paneladmin.ValidatePassword(password); err != nil {
		return err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE users SET hash = ?, must_change = ? WHERE username = ?", hash, mustChange, username)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrNotFound
	}
	for _, query := range []string{
		"DELETE FROM sessions WHERE user_id = (SELECT id FROM users WHERE username = ?)",
		"DELETE FROM mfa_tokens WHERE user_id = (SELECT id FROM users WHERE username = ?)",
	} {
		if _, err := tx.ExecContext(ctx, query, username); err != nil {
			return err
		}
	}
	if err := clearUserLockouts(ctx, tx, username); err != nil {
		return err
	}
	return tx.Commit()
}
