package totp

import (
	"strings"
	"testing"
	"time"
)

// RFC 6238 appendix B (SHA-1 secret "12345678901234567890"); the RFC lists 8
// digits, a 6-digit code is the last six.
func TestRFC6238Vectors(t *testing.T) {
	secret := []byte("12345678901234567890")
	for ts, want := range map[int64]string{59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130"} {
		if got := Code(secret, Step(time.Unix(ts, 0))); got != want {
			t.Errorf("t=%d: %s want %s", ts, got, want)
		}
	}
}

func TestVerifyWindow(t *testing.T) {
	secret := []byte("12345678901234567890")
	now := time.Unix(1111111109, 0)
	for d, ok := range map[int64]bool{-2: false, -1: true, 0: true, 1: true, 2: false} {
		step, got := Verify(secret, Code(secret, Step(now)+d), now)
		if got != ok || (ok && step != Step(now)+d) {
			t.Errorf("offset %d: %v %d", d, got, step)
		}
	}
	if _, ok := Verify(secret, "12345", now); ok {
		t.Error("short code accepted")
	}
	if _, ok := Verify(secret, "", now); ok {
		t.Error("empty code accepted")
	}
	c := Code(secret, Step(now))
	if _, ok := Verify(secret, c[:3]+" "+c[3:], now); !ok {
		t.Error("spaced code rejected")
	}
}

func TestURI(t *testing.T) {
	u := URI("lemp panel", "bob", []byte("12345678901234567890"))
	if !strings.HasPrefix(u, "otpauth://totp/lemp%20panel:bob?") || !strings.Contains(u, "secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ") {
		t.Error(u)
	}
}
