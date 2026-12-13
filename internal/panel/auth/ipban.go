package auth

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Login bans: failed logins are also counted per client IP across every
// username, so an attacker rotating usernames from one address is stopped.
// The ban is panel-level (no firewall involved) and only guards the login
// routes.
const (
	ipBanThreshold = 10               // failures within ipBanWindow that trigger a ban
	ipBanWindow    = 15 * time.Minute // counting window
	ipBanBase      = time.Hour        // first ban; each repeat strike doubles it
	ipBanMax       = 24 * time.Hour   // longest ban
	// ipStrikeMemory is how long after a ban ends a new ban still counts as a repeat strike.
	ipStrikeMemory = 24 * time.Hour
)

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

// failIP counts one failed attempt for ip and bans it once it reaches
// ipBanThreshold within ipBanWindow. An IP with a live session of an enabled
// user is never counted, so an admin mistyping a 2FA code from the address
// they are logged in from does not lock themselves out.
func (s *Service) failIP(ip string, now int64) error {
	if ip == "" {
		return nil
	}
	var live string
	err := s.db.QueryRow(`SELECT s.ip FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.ip = ? AND s.expires_at > ? AND u.disabled = 0 LIMIT 1`, ip, now).Scan(&live)
	if err == nil {
		return nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	windowStart := now - int64(ipBanWindow/time.Second)
	if _, err := s.db.Exec(`INSERT INTO ip_failures (ip, count, window_start) VALUES (?, 1, ?)
		ON CONFLICT(ip) DO UPDATE SET
			count = CASE WHEN window_start <= ? THEN 1 ELSE count + 1 END,
			window_start = CASE WHEN window_start <= ? THEN excluded.window_start ELSE window_start END`,
		ip, now, windowStart, windowStart); err != nil {
		return err
	}
	var count int
	if err := s.db.QueryRow(`SELECT count FROM ip_failures WHERE ip = ?`, ip).Scan(&count); err != nil {
		return err
	}
	if count < ipBanThreshold {
		return nil
	}
	return s.ban(ip, now)
}

// ban bans ip, doubling the previous ban's length when it ended less than
// ipStrikeMemory ago, and restarts its failure count.
func (s *Service) ban(ip string, now int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	strikes := 1
	var prevStrikes int
	var prevUntil int64
	err = tx.QueryRow(`SELECT strikes, until FROM ip_bans WHERE ip = ?`, ip).Scan(&prevStrikes, &prevUntil)
	if err == nil && prevUntil > now-int64(ipStrikeMemory/time.Second) {
		strikes = prevStrikes + 1
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	until := now + int64(banLength(strikes)/time.Second)
	if _, err := tx.Exec(`INSERT INTO ip_bans (ip, until, reason, created_at, strikes) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(ip) DO UPDATE SET until = excluded.until, reason = excluded.reason,
			created_at = excluded.created_at, strikes = excluded.strikes`,
		ip, until, "too many failed logins", now, strikes); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM ip_failures WHERE ip = ?`, ip); err != nil {
		return err
	}
	return tx.Commit()
}

// banLength is ipBanBase doubled for every strike after the first, capped at ipBanMax.
func banLength(strikes int) time.Duration {
	d := ipBanBase
	for i := 1; i < strikes && d < ipBanMax; i++ {
		d *= 2
	}
	if d > ipBanMax {
		d = ipBanMax
	}
	return d
}

// clearIPFailures forgets ip's failure count after a successful login.
func (s *Service) clearIPFailures(exec sqlExecutor, ip string) error {
	_, err := exec.Exec(`DELETE FROM ip_failures WHERE ip = ?`, ip)
	return err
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
	_, err = s.db.Exec(`DELETE FROM ip_failures WHERE ip = ?`, ip)
	return err
}
