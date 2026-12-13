package auth

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Login attempts. Every check of a login factor (password, TOTP or recovery
// code, passkey, and the re-verification before a sensitive 2FA change) runs
// through an attempt for one identity, a client IP and the username tried.
// The attempt owns both failure counters:
//
//   - the per-user lockout (login_failures, keyed "ip|username"): maxFailures
//     failures lock that pair for lockFor;
//   - the login ban (ip_failures, ip_bans): ipBanThreshold failures from one IP
//     within ipBanWindow, across every username, ban the IP for banLength.
//
// No other code writes login_failures or ip_failures.
const (
	maxFailures = 5
	lockFor     = 15 * time.Minute

	ipBanThreshold = 10               // failures within ipBanWindow that trigger a ban
	ipBanWindow    = 15 * time.Minute // counting window
	ipBanBase      = time.Hour        // first ban; each repeat strike doubles it
	ipBanMax       = 24 * time.Hour   // longest ban
	// ipStrikeMemory is how long after a ban ends a new ban still counts as a repeat strike.
	ipStrikeMemory = 24 * time.Hour
)

// attempt is one login attempt by a client IP for a username, at one instant.
type attempt struct {
	s        *Service
	ip, user string
	now      int64
}

func (s *Service) newAttempt(ip, username string) attempt {
	return attempt{s: s, ip: ip, user: username, now: s.now().Unix()}
}

// key is the per-user lockout key. An IP never contains '|'.
func (a attempt) key() string { return a.ip + "|" + a.user }

// verify runs check unless the identity is locked out, and returns the outcome:
// ErrLocked without running check; check's error unchanged otherwise. A rejected
// factor (ErrInvalidCredentials, ErrInvalidCode, ErrInvalidWebAuthn) is recorded
// as a failure for the lockout and the login ban first. Other errors are not
// counted. A nil outcome resets nothing: the caller calls succeeded once the
// whole login (or re-verification) has passed.
func (a attempt) verify(check func() error) error {
	until, err := a.lockedUntil()
	if err != nil {
		return err
	}
	if until > a.now {
		return ErrLocked
	}
	err = check()
	if rejectedFactor(err) {
		if ferr := a.fail(); ferr != nil {
			return ferr
		}
	}
	return err
}

// succeeded forgets the identity's lockout failures and its IP's ban failures.
// Run it on tx to make the reset part of creating the session.
func (a attempt) succeeded(exec sqlExecutor) error {
	if _, err := exec.Exec(`DELETE FROM login_failures WHERE key = ?`, a.key()); err != nil {
		return err
	}
	_, err := exec.Exec(`DELETE FROM ip_failures WHERE ip = ?`, a.ip)
	return err
}

func rejectedFactor(err error) bool {
	return errors.Is(err, ErrInvalidCredentials) || errors.Is(err, ErrInvalidCode) || errors.Is(err, ErrInvalidWebAuthn)
}

func (a attempt) lockedUntil() (int64, error) {
	var until int64
	err := a.s.db.QueryRow(`SELECT locked_until FROM login_failures WHERE key = ?`, a.key()).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return until, err
}

// fail counts one failure towards the login ban and the lockout. The lockout
// locks after maxFailures; a lock that has expired restarts the count.
func (a attempt) fail() error {
	if err := a.failIP(); err != nil {
		return err
	}
	_, err := a.s.db.Exec(`INSERT INTO login_failures (key, count, locked_until) VALUES (?, 1, 0)
		ON CONFLICT(key) DO UPDATE SET
			count = CASE WHEN locked_until > 0 THEN 1 ELSE count + 1 END,
			locked_until = CASE WHEN locked_until = 0 AND count + 1 >= ? THEN ? ELSE 0 END`,
		a.key(), maxFailures, lockEnd(a.now))
	return err
}

// failIP counts one failure for the IP and bans it once it reaches
// ipBanThreshold within ipBanWindow. An IP with a live session of an enabled
// user is never counted, so an admin mistyping a 2FA code from the address
// they are logged in from does not lock themselves out.
func (a attempt) failIP() error {
	if a.ip == "" {
		return nil
	}
	db := a.s.db
	var live string
	err := db.QueryRow(`SELECT s.ip FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.ip = ? AND s.expires_at > ? AND u.disabled = 0 LIMIT 1`, a.ip, a.now).Scan(&live)
	if err == nil {
		return nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	cutoff := ipWindowCutoff(a.now)
	if _, err := db.Exec(`INSERT INTO ip_failures (ip, count, window_start) VALUES (?, 1, ?)
		ON CONFLICT(ip) DO UPDATE SET
			count = CASE WHEN window_start <= ? THEN 1 ELSE count + 1 END,
			window_start = CASE WHEN window_start <= ? THEN excluded.window_start ELSE window_start END`,
		a.ip, a.now, cutoff, cutoff); err != nil {
		return err
	}
	var count int
	if err := db.QueryRow(`SELECT count FROM ip_failures WHERE ip = ?`, a.ip).Scan(&count); err != nil {
		return err
	}
	if count < ipBanThreshold {
		return nil
	}
	return a.ban()
}

// ban bans the IP, escalating per banStrikes, and restarts its failure count.
func (a attempt) ban() error {
	tx, err := a.s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var prevStrikes int
	var prevUntil int64
	err = tx.QueryRow(`SELECT strikes, until FROM ip_bans WHERE ip = ?`, a.ip).Scan(&prevStrikes, &prevUntil)
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	strikes := banStrikes(found, prevStrikes, prevUntil, a.now)
	until := a.now + int64(banLength(strikes)/time.Second)
	if _, err := tx.Exec(`INSERT INTO ip_bans (ip, until, reason, created_at, strikes) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(ip) DO UPDATE SET until = excluded.until, reason = excluded.reason,
			created_at = excluded.created_at, strikes = excluded.strikes`,
		a.ip, until, "too many failed logins", a.now, strikes); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM ip_failures WHERE ip = ?`, a.ip); err != nil {
		return err
	}
	return tx.Commit()
}

// forgetIPFailures drops ip's login ban failure count (when a ban is lifted).
func (s *Service) forgetIPFailures(ip string) error {
	_, err := s.db.Exec(`DELETE FROM ip_failures WHERE ip = ?`, ip)
	return err
}

// clearUserLockouts drops every lockout of username, from any IP (when the
// password is reset).
func clearUserLockouts(ctx context.Context, tx *sql.Tx, username string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM login_failures WHERE substr(key, instr(key, '|') + 1) = ?`, username)
	return err
}

// lockEnd is when a lockout that starts at now ends.
func lockEnd(now int64) int64 { return now + int64(lockFor/time.Second) }

// ipWindowCutoff is the start time at or before which an IP's counting window
// has run out at now: the next failure starts a new window.
func ipWindowCutoff(now int64) int64 { return now - int64(ipBanWindow/time.Second) }

// banStrikes is the strike number of a new ban at now: one more than the
// previous ban's when that one (found) ended less than ipStrikeMemory ago, else 1.
func banStrikes(found bool, prevStrikes int, prevUntil, now int64) int {
	if found && prevUntil > now-int64(ipStrikeMemory/time.Second) {
		return prevStrikes + 1
	}
	return 1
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
