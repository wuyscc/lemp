package server

import (
	"strconv"
	"strings"
	"time"

	"meow/internal/panel/helper"
)

var scheduleAliases = map[string]string{
	"@hourly": "0 * * * *", "@daily": "0 0 * * *", "@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *",
}

type cronSpec struct {
	min, hour, dom, mon, dow uint64 // bit sets
	domStar, dowStar         bool
}

// parseSchedule reads a schedule accepted by helper.ValidCronSchedule.
func parseSchedule(s string) (cronSpec, bool) {
	if a, ok := scheduleAliases[s]; ok {
		s = a
	}
	if !helper.ValidCronSchedule(s) {
		return cronSpec{}, false
	}
	f := strings.Split(s, " ")
	var c cronSpec
	c.min, c.hour, c.dom, c.mon, c.dow = bits(f[0], 0, 59), bits(f[1], 0, 23), bits(f[2], 1, 31), bits(f[3], 1, 12), bits(f[4], 0, 7)
	if c.dow&(1<<7) != 0 { // 7 is Sunday too
		c.dow |= 1
	}
	c.domStar, c.dowStar = strings.HasPrefix(f[2], "*"), strings.HasPrefix(f[4], "*")
	return c, true
}

// bits expands a validated field (comma list of N, A-B, * with optional /STEP).
func bits(field string, lo, hi int) uint64 {
	var m uint64
	for _, part := range strings.Split(field, ",") {
		base, stepS, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			step, _ = strconv.Atoi(stepS)
		}
		a, b := lo, hi
		if base != "*" {
			x, y, isRange := strings.Cut(base, "-")
			a, _ = strconv.Atoi(x)
			b = a
			if isRange {
				b, _ = strconv.Atoi(y)
			}
		}
		for i := a; i <= b; i += step {
			m |= 1 << i
		}
	}
	return m
}

func (c cronSpec) dayMatch(t time.Time) bool {
	dom, dow := c.dom&(1<<t.Day()) != 0, c.dow&(1<<int(t.Weekday())) != 0
	if !c.domStar && !c.dowStar { // classic cron: either may match
		return dom || dow
	}
	return dom && dow
}

// nextRun returns the first minute strictly after t that matches schedule, in
// t's location. ok is false for an invalid schedule or one that never fires
// within five years (such as February 30th).
func nextRun(schedule string, after time.Time) (time.Time, bool) {
	c, ok := parseSchedule(schedule)
	if !ok {
		return time.Time{}, false
	}
	t := after.Truncate(time.Minute).Add(time.Minute)
	loc, limit := t.Location(), t.AddDate(5, 0, 0)
	for t.Before(limit) {
		y, mo, d := t.Date()
		switch {
		case c.mon&(1<<int(mo)) == 0:
			t = time.Date(y, mo+1, 1, 0, 0, 0, 0, loc)
		case !c.dayMatch(t):
			t = time.Date(y, mo, d+1, 0, 0, 0, 0, loc)
		case c.hour&(1<<t.Hour()) == 0:
			t = time.Date(y, mo, d, t.Hour()+1, 0, 0, 0, loc)
		case c.min&(1<<t.Minute()) == 0:
			t = t.Add(time.Minute)
		default:
			return t, true
		}
	}
	return time.Time{}, false
}
