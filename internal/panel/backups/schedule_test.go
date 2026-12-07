package backups

import (
	"testing"
	"time"
)

func TestNextRun(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct{ spec, after, want string }{
		{"@daily", "2026-03-10 12:30", "2026-03-11 00:00"},
		{"@hourly", "2026-03-10 12:30", "2026-03-10 13:00"},
		{"@hourly", "2026-03-10 12:00", "2026-03-10 13:00"}, // strictly after
		{"@weekly", "2026-03-10 12:30", "2026-03-15 00:00"}, // Sunday
		{"@monthly", "2026-03-10 12:30", "2026-04-01 00:00"},
		{"@yearly", "2026-03-10 12:30", "2027-01-01 00:00"},
		{"*/15 * * * *", "2026-03-10 12:50", "2026-03-10 13:00"},
		{"30 3 * * *", "2026-03-10 03:30", "2026-03-11 03:30"},
		{"0 2 * * 1-5", "2026-03-13 03:00", "2026-03-16 02:00"}, // Fri -> Mon
		{"0 0 31 * *", "2026-04-01 00:00", "2026-05-31 00:00"},  // April has 30 days
		{"0 0 29 2 *", "2026-01-01 00:00", "2028-02-29 00:00"},
		{"5,35 1 * * 7", "2026-03-10 00:00", "2026-03-15 01:05"}, // 7 = Sunday
		{"0 0 1 * 1", "2026-03-10 00:00", "2026-03-16 00:00"},    // dom OR dow when both set
		{"10-20/5 * * * *", "2026-03-10 12:11", "2026-03-10 12:15"},
	}
	for _, c := range cases {
		got, ok := nextRun(c.spec, at(c.after))
		if !ok || !got.Equal(at(c.want)) {
			t.Errorf("%s after %s: got %v ok=%v, want %s", c.spec, c.after, got, ok, c.want)
		}
	}
	for _, bad := range []string{"", "* * * *", "61 * * * *", "@reboot", "a b c d e", "0 0 30 2 *"} {
		if _, ok := nextRun(bad, at("2026-01-01 00:00")); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}
