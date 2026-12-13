package auth

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Login bans: failed logins are also counted per client IP across every
// username, so an attacker rotating usernames from one address is stopped (see
// attempt.go). The ban is panel-level (no firewall involved) and only guards
// the login routes.

// ErrIPBanned means the client IP is banned from logging in.
var ErrIPBanned = errors.New("ip banned")

// IPBan is an active login ban.
type IPBan struct {
	IP        string    `json:"ip"`
	Until     time.Time `json:"until"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
	Strikes   int       `json:"strikes"`
}

// CheckIPBan returns ErrIPBanned while ip is banned. Call it before any credential work.
func (s *Service) CheckIPBan(ip string) error {
	var until int64
	err := s.db.QueryRow(`SELECT until FROM ip_bans WHERE ip = ?`, ip).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	if until > s.now().Unix() {
		return ErrIPBanned
	}
	return nil
}

// ListIPBans returns the active bans, the latest ending first.
func (s *Service) ListIPBans() ([]IPBan, error) {
	rows, err := s.db.Query(`SELECT ip, until, reason, created_at, strikes FROM ip_bans
		WHERE until > ? ORDER BY until DESC, ip`, s.now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IPBan{}
	for rows.Next() {
		var b IPBan
		var until, created int64
		if err := rows.Scan(&b.IP, &until, &b.Reason, &created, &b.Strikes); err != nil {
			return nil, err
		}
		b.Until, b.CreatedAt = time.Unix(until, 0).UTC(), time.Unix(created, 0).UTC()
		out = append(out, b)
	}
	return out, rows.Err()
}

// Unban lifts the ban on ip and forgets its strikes and failures. ErrNotFound if ip is not banned.
func (s *Service) Unban(ip string) error {
	ip = strings.TrimSpace(ip)
	res, err := s.db.Exec(`DELETE FROM ip_bans WHERE ip = ? AND until > ?`, ip, s.now().Unix())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return s.forgetIPFailures(ip)
}
