package auth

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"meow/internal/panel/totp"
)

func TestBanLength(t *testing.T) {
	for _, tc := range []struct {
		strikes int
		want    time.Duration
	}{
		{0, time.Hour}, {1, time.Hour}, {2, 2 * time.Hour}, {3, 4 * time.Hour}, {4, 8 * time.Hour},
		{5, 16 * time.Hour}, {6, 24 * time.Hour}, {7, 24 * time.Hour}, {100, 24 * time.Hour},
	} {
		if got := banLength(tc.strikes); got != tc.want {
			t.Errorf("banLength(%d) = %s, want %s", tc.strikes, got, tc.want)
		}
	}
}

func TestBanStrikes(t *testing.T) {
	const now = 1_700_000_000
	memory := int64(ipStrikeMemory / time.Second)
	for _, tc := range []struct {
		name      string
		found     bool
		prev      int
		prevUntil int64
		want      int
	}{
		{"first ban", false, 0, 0, 1},
		{"previous ban still running", true, 2, now + 60, 3},
		{"previous ban ended within memory", true, 3, now - memory + 1, 4},
		{"previous ban ended exactly memory ago", true, 3, now - memory, 1},
		{"previous ban long gone", true, 5, now - 2*memory, 1},
	} {
		if got := banStrikes(tc.found, tc.prev, tc.prevUntil, now); got != tc.want {
			t.Errorf("%s: banStrikes = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestAttemptWindowArithmetic(t *testing.T) {
	const now = 1_700_000_000
	if got := lockEnd(now); got != now+15*60 {
		t.Errorf("lockEnd = %d", got)
	}
	if got := ipWindowCutoff(now); got != now-15*60 {
		t.Errorf("ipWindowCutoff = %d", got)
	}
}

// failAttempts records n rejected factors for ip|user through an attempt.
func failAttempts(t *testing.T, s *Service, ip, user string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		err := s.newAttempt(ip, user).verify(func() error { return ErrInvalidCode })
		if !errors.Is(err, ErrInvalidCode) && !errors.Is(err, ErrLocked) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
}

// failSpread records n rejected factors from ip, each for another username, so
// only the login ban counts them.
func failSpread(t *testing.T, s *Service, ip string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		failAttempts(t, s, ip, fmt.Sprintf("user%d", i), 1)
	}
}

func isLocked(s *Service, ip, user string) bool {
	return errors.Is(s.newAttempt(ip, user).verify(func() error { return nil }), ErrLocked)
}

func isBanned(s *Service, ip string) bool { return errors.Is(s.CheckIPBan(ip), ErrIPBanned) }

func TestAttemptCounters(t *testing.T) {
	const ip, ip2 = "203.0.113.7", "203.0.113.8"
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, s *Service, now *time.Time)
	}{
		{"lockout at maxFailures", func(t *testing.T, s *Service, _ *time.Time) {
			failAttempts(t, s, ip, "bob", maxFailures-1)
			if isLocked(s, ip, "bob") {
				t.Fatal("locked below the threshold")
			}
			failAttempts(t, s, ip, "bob", 1)
			if !isLocked(s, ip, "bob") {
				t.Fatal("not locked at the threshold")
			}
		}},
		{"a locked identity does not run the check", func(t *testing.T, s *Service, _ *time.Time) {
			failAttempts(t, s, ip, "bob", maxFailures)
			ran := false
			if err := s.newAttempt(ip, "bob").verify(func() error { ran = true; return nil }); !errors.Is(err, ErrLocked) || ran {
				t.Fatalf("err %v, ran %v", err, ran)
			}
		}},
		{"lockout expires and the count restarts", func(t *testing.T, s *Service, now *time.Time) {
			failAttempts(t, s, ip, "bob", maxFailures)
			*now = now.Add(lockFor)
			if isLocked(s, ip, "bob") {
				t.Fatal("still locked after lockFor")
			}
			failAttempts(t, s, ip, "bob", 1)
			if isLocked(s, ip, "bob") {
				t.Fatal("expired lock did not restart the count")
			}
		}},
		{"ban at the threshold within the window", func(t *testing.T, s *Service, _ *time.Time) {
			failSpread(t, s, ip, ipBanThreshold-1)
			if isBanned(s, ip) {
				t.Fatal("banned below the threshold")
			}
			failSpread(t, s, ip, 1)
			if !isBanned(s, ip) {
				t.Fatal("not banned at the threshold")
			}
		}},
		{"failures outside the window do not count", func(t *testing.T, s *Service, now *time.Time) {
			failSpread(t, s, ip, ipBanThreshold-1)
			*now = now.Add(ipBanWindow)
			failSpread(t, s, ip, 1)
			if isBanned(s, ip) {
				t.Fatal("banned with failures from an old window")
			}
		}},
		{"ban escalates and caps", func(t *testing.T, s *Service, now *time.Time) {
			for strike := 1; strike <= 7; strike++ {
				failSpread(t, s, ip, ipBanThreshold)
				bans, err := s.ListIPBans()
				if err != nil || len(bans) != 1 || bans[0].Strikes != strike || bans[0].Until.Sub(*now) != banLength(strike) {
					t.Fatalf("strike %d: %+v %v", strike, bans, err)
				}
				*now = bans[0].Until
			}
			if banLength(7) != ipBanMax {
				t.Fatal("no cap")
			}
		}},
		{"success resets both counters", func(t *testing.T, s *Service, _ *time.Time) {
			failAttempts(t, s, ip, "bob", maxFailures-1)
			failSpread(t, s, ip, ipBanThreshold-1-(maxFailures-1))
			if err := s.newAttempt(ip, "bob").succeeded(s.db); err != nil {
				t.Fatal(err)
			}
			failAttempts(t, s, ip, "bob", maxFailures-1)
			failSpread(t, s, ip, ipBanThreshold-1-(maxFailures-1))
			if isLocked(s, ip, "bob") || isBanned(s, ip) {
				t.Fatal("success did not reset the counters")
			}
		}},
		{"live session exempts the IP from the ban, not from the lockout", func(t *testing.T, s *Service, _ *time.Time) {
			seed(t, s)
			if _, _, err := login(s, "bob", ip, "secret-pass"); err != nil {
				t.Fatal(err)
			}
			failSpread(t, s, ip, 3*ipBanThreshold)
			if isBanned(s, ip) {
				t.Fatal("IP with a live session was banned")
			}
			failAttempts(t, s, ip, "bob", maxFailures)
			if !isLocked(s, ip, "bob") {
				t.Fatal("live session lifted the lockout")
			}
		}},
		{"a disabled user's session does not exempt the IP", func(t *testing.T, s *Service, _ *time.Time) {
			seed(t, s)
			if _, _, err := login(s, "bob", ip, "secret-pass"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE users SET disabled = 1 WHERE username = 'bob'`); err != nil {
				t.Fatal(err)
			}
			failSpread(t, s, ip, ipBanThreshold)
			if !isBanned(s, ip) {
				t.Fatal("disabled user's session exempted the IP")
			}
		}},
		{"lockout is per ip and username, ban per IP", func(t *testing.T, s *Service, _ *time.Time) {
			failAttempts(t, s, ip, "bob", maxFailures)
			if isLocked(s, ip2, "bob") || isLocked(s, ip, "alice") {
				t.Fatal("lockout leaked to another ip or username")
			}
			failSpread(t, s, ip, ipBanThreshold)
			if !isBanned(s, ip) || isBanned(s, ip2) {
				t.Fatal("ban not per IP")
			}
		}},
		{"errors other than a rejected factor are not counted", func(t *testing.T, s *Service, _ *time.Time) {
			boom := errors.New("boom")
			for i := 0; i < 2*ipBanThreshold; i++ {
				if err := s.newAttempt(ip, "bob").verify(func() error { return boom }); err != boom {
					t.Fatalf("attempt %d: %v", i, err)
				}
			}
			if isLocked(s, ip, "bob") || isBanned(s, ip) {
				t.Fatal("a non-factor error was counted")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, now := newSvc(t)
			tc.run(t, s, now)
		})
	}
}

// A sensitive re-verification that passes resets the IP's ban failures as
// well as the lockout, like a completed login.
func TestVerifySensitiveSuccessResetsBothCounters(t *testing.T) {
	s, now, id := newUser(t)
	secret, _ := enable(t, s, now, id)
	const ip = "203.0.113.7"
	*now = now.Add(time.Minute)
	if _, err := s.RegenerateRecovery(id, ip, "000000"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("bad code: %v", err)
	}
	failAttempts(t, s, ip, "bob", maxFailures-2)
	failSpread(t, s, ip, ipBanThreshold-maxFailures)
	// bob has maxFailures-1 failures, the IP ipBanThreshold-1.
	if _, err := s.RegenerateRecovery(id, ip, totp.Code(secret, totp.Step(*now))); err != nil {
		t.Fatal(err)
	}
	failAttempts(t, s, ip, "bob", 1)
	failSpread(t, s, ip, ipBanThreshold-2)
	if isBanned(s, ip) || isLocked(s, ip, "bob") {
		t.Fatal("re-verification did not reset the counters")
	}
}
