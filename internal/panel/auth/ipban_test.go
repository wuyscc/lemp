package auth

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// failLogins makes n failed password logins from ip, each with a different
// username so the per-user lockout never kicks in.
func failLogins(t *testing.T, s *Service, ip string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, _, err := login(s, fmt.Sprintf("nobody%d", i), ip, "wrong"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
}

func TestIPBanThresholdAndExpiry(t *testing.T) {
	s, now := newSvc(t)
	failLogins(t, s, "203.0.113.7", ipBanThreshold-1)
	if err := s.CheckIPBan("203.0.113.7"); err != nil {
		t.Fatalf("banned below the threshold: %v", err)
	}
	failLogins(t, s, "203.0.113.7", 1)
	if err := s.CheckIPBan("203.0.113.7"); !errors.Is(err, ErrIPBanned) {
		t.Fatalf("not banned at the threshold: %v", err)
	}
	if err := s.CheckIPBan("203.0.113.8"); err != nil {
		t.Fatalf("another IP is banned: %v", err)
	}
	bans, err := s.ListIPBans()
	if err != nil || len(bans) != 1 || bans[0].Strikes != 1 || bans[0].Until.Sub(*now) != ipBanBase {
		t.Fatalf("bans = %+v, %v", bans, err)
	}
	*now = now.Add(ipBanBase)
	if err := s.CheckIPBan("203.0.113.7"); err != nil {
		t.Fatalf("ban did not expire: %v", err)
	}
	if bans, _ := s.ListIPBans(); len(bans) != 0 {
		t.Fatalf("expired ban listed: %+v", bans)
	}
}

func TestIPFailuresOutsideTheWindowDoNotCount(t *testing.T) {
	s, now := newSvc(t)
	failLogins(t, s, "203.0.113.7", ipBanThreshold-1)
	*now = now.Add(ipBanWindow)
	failLogins(t, s, "203.0.113.7", 1)
	if err := s.CheckIPBan("203.0.113.7"); err != nil {
		t.Fatalf("failures from an old window counted: %v", err)
	}
}

func TestIPBanEscalates(t *testing.T) {
	s, now := newSvc(t)
	want := []time.Duration{time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 16 * time.Hour, 24 * time.Hour, 24 * time.Hour}
	for i, d := range want {
		failLogins(t, s, "203.0.113.7", ipBanThreshold)
		bans, err := s.ListIPBans()
		if err != nil || len(bans) != 1 || bans[0].Strikes != i+1 || bans[0].Until.Sub(*now) != d {
			t.Fatalf("strike %d: bans = %+v, %v; want %s", i+1, bans, err, d)
		}
		*now = bans[0].Until
	}
	// A ban long after the last one starts over.
	*now = now.Add(ipStrikeMemory + time.Second)
	failLogins(t, s, "203.0.113.7", ipBanThreshold)
	if bans, _ := s.ListIPBans(); len(bans) != 1 || bans[0].Strikes != 1 {
		t.Fatalf("strikes did not reset: %+v", bans)
	}
}

func TestSuccessfulLoginClearsIPFailures(t *testing.T) {
	s, _ := newSvc(t)
	if err := s.EnsureAdminWith(nil, "alice", "s3cr3t-pass", false); err != nil {
		t.Fatal(err)
	}
	failLogins(t, s, "203.0.113.7", ipBanThreshold-1)
	tok, _, err := login(s, "alice", "203.0.113.7", "s3cr3t-pass")
	if err != nil {
		t.Fatal(err)
	}
	s.Logout(tok) // no live session: the next failures count again
	failLogins(t, s, "203.0.113.7", ipBanThreshold-1)
	if err := s.CheckIPBan("203.0.113.7"); err != nil {
		t.Fatalf("count was not reset by the login: %v", err)
	}
}

func TestIPWithLiveSessionIsNeverBanned(t *testing.T) {
	s, _ := newSvc(t)
	if err := s.EnsureAdminWith(nil, "alice", "s3cr3t-pass", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := login(s, "alice", "10.0.0.5", "s3cr3t-pass"); err != nil {
		t.Fatal(err)
	}
	failLogins(t, s, "10.0.0.5", 3*ipBanThreshold)
	if err := s.CheckIPBan("10.0.0.5"); err != nil {
		t.Fatalf("IP with a live session was banned: %v", err)
	}
}

func TestIPBanAndUserLockoutAreSeparate(t *testing.T) {
	s, _ := newSvc(t)
	if err := s.EnsureAdminWith(nil, "alice", "s3cr3t-pass", false); err != nil {
		t.Fatal(err)
	}
	// Locking alice from one IP does not ban it: the lockout stops counting.
	for i := 0; i < 2*maxFailures; i++ {
		login(s, "alice", "203.0.113.7", "wrong")
	}
	if err := s.CheckIPBan("203.0.113.7"); err != nil {
		t.Fatalf("user lockout banned the IP: %v", err)
	}
	if _, _, err := login(s, "alice", "203.0.113.7", "s3cr3t-pass"); !errors.Is(err, ErrLocked) {
		t.Fatalf("alice not locked: %v", err)
	}
	// Banning another IP leaves alice's login from elsewhere alone.
	failLogins(t, s, "203.0.113.9", ipBanThreshold)
	if _, _, err := login(s, "alice", "198.51.100.1", "s3cr3t-pass"); err != nil {
		t.Fatalf("login from another IP: %v", err)
	}
}

func TestUnban(t *testing.T) {
	s, _ := newSvc(t)
	failLogins(t, s, "203.0.113.7", ipBanThreshold)
	if err := s.Unban("203.0.113.7"); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckIPBan("203.0.113.7"); err != nil {
		t.Fatalf("still banned: %v", err)
	}
	if err := s.Unban("203.0.113.7"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second unban: %v", err)
	}
	failLogins(t, s, "203.0.113.7", ipBanThreshold)
	if bans, _ := s.ListIPBans(); len(bans) != 1 || bans[0].Strikes != 1 {
		t.Fatalf("unban kept the strikes: %+v", bans)
	}
}
