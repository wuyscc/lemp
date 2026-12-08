package auth

import (
	"context"

	"meow/internal/core/paneladmin"
)

// ResetPassword is the local administrator recovery path. It ends sessions and
// outstanding login challenges while preserving second factors and API tokens.
func (s *Service) ResetPassword(ctx context.Context, username, password string) error {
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
	result, err := tx.ExecContext(ctx, "UPDATE users SET hash = ?, must_change = 0 WHERE username = ?", hash, username)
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
		"DELETE FROM login_failures WHERE substr(key, instr(key, '|') + 1) = ?",
	} {
		if _, err := tx.ExecContext(ctx, query, username); err != nil {
			return err
		}
	}
	return tx.Commit()
}
