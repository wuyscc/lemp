package helper

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/hostlock"
	"meow/internal/core/sys"
	"meow/internal/panel/helper/rpc"
)

func TestTimezoneSetOnlyAcceptsListedZones(t *testing.T) {
	s, _ := newTestServer(t)
	zone := "UTC"
	var calls []string
	s.cfg.Runner = sys.RunnerFunc(func(_ context.Context, c sys.Cmd) (sys.Result, error) {
		calls = append(calls, c.String())
		switch {
		case strings.HasPrefix(c.String(), "timedatectl show"):
			return sys.Result{Stdout: []byte(zone + "\n")}, nil
		case strings.HasPrefix(c.String(), "timedatectl list-timezones"):
			return sys.Result{Stdout: []byte("Europe/Berlin\nUTC\n")}, nil
		case strings.HasPrefix(c.String(), "timedatectl set-timezone"):
			zone = c.Args[len(c.Args)-1]
		}
		return sys.Result{}, nil
	})
	set := func(z string) (any, error) {
		raw, _ := json.Marshal(rpc.TimezoneArgs{Zone: z})
		return s.timezoneSet(context.Background(), raw)
	}
	if _, err := set("../../etc/passwd"); err == nil {
		t.Fatal("accepted a path as a zone")
	}
	if _, err := set("Mars/Base"); err == nil {
		t.Fatal("accepted an unknown zone")
	}
	for _, c := range calls {
		if strings.Contains(c, "set-timezone") {
			t.Fatalf("ran %q for a refused zone", c)
		}
	}
	got, err := set("Europe/Berlin")
	if err != nil || got.(rpc.TimezoneInfo).Zone != "Europe/Berlin" || zone != "Europe/Berlin" {
		t.Fatalf("set: %v %v zone=%s", got, err, zone)
	}
}

// fakeTimers stands in for systemd's transient timers: systemd-run
// --on-active adds a pending timer and `systemctl stop <prefix>*.timer`
// drops the pending ones.
type fakeTimers struct {
	pending map[string][]string // unit -> command it runs
	calls   []sys.Cmd
}

func (f *fakeTimers) run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	f.calls = append(f.calls, c)
	switch {
	case strings.HasPrefix(c.String(), "timedatectl show"):
		return sys.Result{Stdout: []byte("UTC\n")}, nil
	case strings.HasPrefix(c.String(), "timedatectl list-timezones"):
		return sys.Result{Stdout: []byte("Asia/Ho_Chi_Minh\nEurope/Berlin\nUTC\n")}, nil
	case c.Name == "systemctl" && len(c.Args) == 2 && c.Args[0] == "stop" && strings.HasSuffix(c.Args[1], "*.timer"):
		prefix := strings.TrimSuffix(c.Args[1], "*.timer")
		for u := range f.pending {
			if strings.HasPrefix(u, prefix) {
				delete(f.pending, u)
			}
		}
	case c.Name == "systemd-run":
		unit, delayed, rest := "", false, []string(nil)
		for i, a := range c.Args {
			switch {
			case strings.HasPrefix(a, "--unit="):
				unit = strings.TrimPrefix(a, "--unit=")
			case strings.HasPrefix(a, "--on-active="):
				delayed = true
			case a == "--":
				rest = c.Args[i+1:]
			}
		}
		if delayed && unit != "" {
			f.pending[unit] = rest
		}
	}
	return sys.Result{}, nil
}

func TestTimezoneSetSchedulesOneDelayedNginxRestart(t *testing.T) {
	s, _ := newTestServer(t)
	f := &fakeTimers{pending: map[string][]string{}}
	s.cfg.Runner = sys.RunnerFunc(f.run)
	set := func(z string) rpc.TimezoneInfo {
		t.Helper()
		raw, _ := json.Marshal(rpc.TimezoneArgs{Zone: z})
		got, err := s.timezoneSet(context.Background(), raw)
		if err != nil {
			t.Fatalf("set %s: %v", z, err)
		}
		return got.(rpc.TimezoneInfo)
	}
	if got := set("Asia/Ho_Chi_Minh"); got.Zone != "Asia/Ho_Chi_Minh" || !got.NginxRestarting {
		t.Fatalf("reply = %+v, want the new zone and a scheduled restart", got)
	}
	set("Europe/Berlin")

	for _, c := range f.calls {
		if c.Name == "systemctl" && (slices.Contains(c.Args, "nginx") || slices.Contains(c.Args, "nginx.service")) {
			t.Fatalf("ran %q inline; the restart must wait until the reply is out", c)
		}
	}
	if len(f.pending) != 1 {
		t.Fatalf("pending restart timers = %v, want exactly one after two quick saves", f.pending)
	}
	lock := hostlock.Path(s.cfg.Root, "config")
	for unit, cmd := range f.pending {
		if !strings.HasPrefix(unit, nginxRestartUnit) {
			t.Fatalf("unit %q does not use the restart prefix", unit)
		}
		if len(cmd) != 5 || cmd[0] != "/bin/sh" || cmd[1] != "-c" || cmd[4] != lock ||
			!strings.Contains(cmd[2], `flock -w 120 "$lock" systemctl try-restart nginx`) {
			t.Fatalf("timer runs %q, want the restart under the config lock %s", cmd, lock)
		}
	}
}

func TestTimezoneSetKeepsTheZoneWhenSchedulingFails(t *testing.T) {
	s, _ := newTestServer(t)
	f := &fakeTimers{pending: map[string][]string{}}
	s.cfg.Runner = sys.RunnerFunc(func(ctx context.Context, c sys.Cmd) (sys.Result, error) {
		if c.Name == "systemd-run" {
			return sys.Result{}, errors.New("no bus")
		}
		return f.run(ctx, c)
	})
	raw, _ := json.Marshal(rpc.TimezoneArgs{Zone: "Europe/Berlin"})
	got, err := s.timezoneSet(context.Background(), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	if info := got.(rpc.TimezoneInfo); info.Zone != "Europe/Berlin" || info.NginxRestarting {
		t.Fatalf("reply = %+v, want the zone without a scheduled restart", info)
	}
}
