package helper

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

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
