package auth

import "time"

// SessionInfo describes one live session of a user. ID is stable for the session's life.
type SessionInfo struct {
	ID        int64     `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	IP        string    `json:"ip"`
	Current   bool      `json:"current"`
}

// Sessions lists the user's live sessions, newest first; current marks the one holding currentTok.
func (s *Service) Sessions(userID int64, currentTok string) ([]SessionInfo, error) {
	now := s.now().Unix()
	rows, err := s.db.Query(`SELECT rowid, created_at, expires_at, ip, token_hash = ? FROM sessions
		WHERE user_id = ? AND expires_at > ? ORDER BY created_at DESC, rowid DESC`, tokenHash(currentTok), userID, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionInfo{}
	for rows.Next() {
		var x SessionInfo
		var c, e int64
		if err := rows.Scan(&x.ID, &c, &e, &x.IP, &x.Current); err != nil {
			return nil, err
		}
		x.CreatedAt, x.ExpiresAt = time.Unix(c, 0).UTC(), time.Unix(e, 0).UTC()
		out = append(out, x)
	}
	return out, rows.Err()
}

// RevokeSession ends one of the user's sessions; ErrNotFound if it is not theirs or already gone.
func (s *Service) RevokeSession(userID, id int64) error {
	res, err := s.db.Exec(`DELETE FROM sessions WHERE rowid = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
