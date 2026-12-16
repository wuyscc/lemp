package hostunit

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"meow/internal/core/sys"
)

type recordingRunner struct {
	cmds []sys.Cmd
	fn   func(context.Context, sys.Cmd) (sys.Result, error)
}

func (r *recordingRunner) Run(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
	r.cmds = append(r.cmds, cmd)
	if r.fn != nil {
		return r.fn(ctx, cmd)
	}
	return sys.Result{}, nil
}

func TestRunSyncBasicAndFullSpec(t *testing.T) {
	rec := &recordingRunner{}
	r := Runner{Sys: rec, Env: []string{"LC_ALL=C"}}

	if _, err := r.RunSync(context.Background(), UnitSpec{
		Command: []string{"/usr/local/bin/meow", "isolation", "account", "add", "a.example.com"},
	}); err != nil {
		t.Fatalf("RunSync basic: %v", err)
	}
	wantBasic := "systemd-run --wait --pipe --collect --quiet /usr/local/bin/meow isolation account add a.example.com"
	if got := rec.cmds[0].String(); got != wantBasic {
		t.Fatalf("basic cmd = %q, want %q", got, wantBasic)
	}
	if !slices.Equal(rec.cmds[0].Env, []string{"LC_ALL=C"}) {
		t.Fatalf("env = %v, want [LC_ALL=C]", rec.cmds[0].Env)
	}

	var out bytes.Buffer
	rec.cmds = nil
	rec.fn = func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		_, _ = io.WriteString(cmd.Stdout, "ok\n")
		return sys.Result{}, nil
	}
	if _, err := r.RunSync(context.Background(), UnitSpec{
		Unit:           "meow-php-ext-1.service",
		ServiceType:    "exec",
		RuntimeMax:     30 * time.Minute,
		TimeoutStop:    10 * time.Second,
		Stdout:         &out,
		Stderr:         &out,
		Env:            []string{"MEOW_YES=1"},
		Command:        []string{"/usr/local/bin/meow", "php", "ext", "add"},
	}); err != nil {
		t.Fatalf("RunSync full: %v", err)
	}
	wantFull := "systemd-run --wait --pipe --collect --quiet --service-type=exec --unit=meow-php-ext-1.service --property=RuntimeMaxSec=1800000000us --property=TimeoutStopSec=10s --setenv=MEOW_YES=1 /usr/local/bin/meow php ext add"
	if got := rec.cmds[0].String(); got != wantFull {
		t.Fatalf("full cmd = %q, want %q", got, wantFull)
	}
	if out.String() != "ok\n" {
		t.Fatalf("stdout = %q, want %q", out.String(), "ok\n")
	}
}

func TestRunSyncCancellationSemantics(t *testing.T) {
	t.Run("StopOnCancel false leaves unit running", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		rec := &recordingRunner{
			fn: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
				cancel()
				return sys.Result{}, context.Canceled
			},
		}
		_, err := (Runner{Sys: rec}).RunSync(ctx, UnitSpec{
			Unit:         "meow-pkg-upgrade-1.service",
			StopOnCancel: false,
			Command:      []string{"/usr/local/bin/meow", "packages", "upgrade"},
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if len(rec.cmds) != 1 {
			t.Fatalf("cmds = %d, want 1 (no systemctl stop)", len(rec.cmds))
		}
	})

	t.Run("StopOnCancel true stops unit with detached context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var stopCtxErr error
		rec := &recordingRunner{
			fn: func(c context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name == "systemd-run" {
					cancel()
					return sys.Result{}, context.Canceled
				}
				stopCtxErr = c.Err()
				return sys.Result{}, nil
			},
		}
		_, err := (Runner{Sys: rec}).RunSync(ctx, UnitSpec{
			Unit:         "meow-php-ext-1.service",
			StopOnCancel: true,
			Command:      []string{"/usr/local/bin/meow", "php", "ext", "add"},
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if len(rec.cmds) != 2 || rec.cmds[1].String() != "systemctl stop meow-php-ext-1.service" {
			t.Fatalf("cmds = %v, want systemctl stop", rec.cmds)
		}
		if stopCtxErr != nil {
			t.Fatalf("stop ctx err = %v, want nil (detached)", stopCtxErr)
		}
	})

	t.Run("StopOnCancel joins stop error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		stopErr := errors.New("dbus unavailable")
		rec := &recordingRunner{
			fn: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				if cmd.Name == "systemd-run" {
					cancel()
					return sys.Result{}, context.Canceled
				}
				return sys.Result{}, stopErr
			},
		}
		_, err := (Runner{Sys: rec}).RunSync(ctx, UnitSpec{
			Unit:         "meow-php-ext-1.service",
			StopOnCancel: true,
			Command:      []string{"/usr/local/bin/meow", "php", "ext", "add"},
		})
		if !errors.Is(err, context.Canceled) || !errors.Is(err, stopErr) {
			t.Fatalf("err = %v, want both context.Canceled and stopErr", err)
		}
	})
}

func TestStart(t *testing.T) {
	rec := &recordingRunner{}
	_, err := (Runner{Sys: rec, Env: []string{"PATH=/usr/bin"}}).Start(context.Background(), UnitSpec{
		Unit:        "meow-self-update-1.service",
		ServiceType: "exec",
		Command:     []string{"/usr/local/bin/meow", "update"},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	want := "systemd-run --collect --quiet --service-type=exec --unit=meow-self-update-1.service /usr/local/bin/meow update"
	if got := rec.cmds[0].String(); got != want {
		t.Fatalf("cmd = %q, want %q", got, want)
	}
	if !slices.Equal(rec.cmds[0].Env, []string{"PATH=/usr/bin"}) {
		t.Fatalf("env = %v", rec.cmds[0].Env)
	}
}

func TestActiveUnits(t *testing.T) {
	rec := &recordingRunner{
		fn: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
			return sys.Result{
				Stdout: []byte("meow-self-update-abc.service loaded active running /usr/local/bin/meow update\n\nmeow-self-update-def.service loaded activating start /usr/local/bin/meow update\nmeow-self-update-ghi.service loaded deactivating stop /usr/local/bin/meow update\n"),
			}, nil
		},
	}
	units, err := (Runner{Sys: rec}).ActiveUnits(context.Background(), "meow-self-update-*.service")
	if err != nil {
		t.Fatalf("ActiveUnits: %v", err)
	}
	wantCmd := "systemctl list-units --type=service --state=activating,active,deactivating --no-legend --plain meow-self-update-*.service"
	if got := rec.cmds[0].String(); got != wantCmd {
		t.Fatalf("cmd = %q, want %q", got, wantCmd)
	}
	wantUnits := []string{"meow-self-update-abc.service", "meow-self-update-def.service", "meow-self-update-ghi.service"}
	if !slices.Equal(units, wantUnits) {
		t.Fatalf("units = %v, want %v", units, wantUnits)
	}

	rec.fn = func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
		return sys.Result{}, errors.New("systemctl failed")
	}
	if _, err := (Runner{Sys: rec}).ActiveUnits(context.Background(), "meow-self-update-*.service"); err == nil {
		t.Fatal("expected error")
	}
}

func TestObserveDetached(t *testing.T) {
	const unit = "meow-self-update-0123456789abcdef.service"
	isRunning := func(s string) bool { return s == "running" }

	t.Run("already completed skips ActiveUnits", func(t *testing.T) {
		rec := &recordingRunner{}
		val, interrupted, err := ObserveDetached(context.Background(), Runner{Sys: rec}, unit,
			func() (string, error) { return "completed", nil },
			isRunning,
		)
		if err != nil || interrupted || val != "completed" {
			t.Fatalf("got (%q, %v, %v), want (completed, false, nil)", val, interrupted, err)
		}
		if len(rec.cmds) != 0 {
			t.Fatalf("expected no systemctl calls, got %d", len(rec.cmds))
		}
	})

	t.Run("deactivating unit stays running", func(t *testing.T) {
		rec := &recordingRunner{
			fn: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
				return sys.Result{Stdout: []byte(unit + " loaded deactivating stop\n")}, nil
			},
		}
		reads := 0
		val, interrupted, err := ObserveDetached(context.Background(), Runner{Sys: rec}, unit,
			func() (string, error) {
				reads++
				return "running", nil
			},
			isRunning,
		)
		if err != nil || interrupted || val != "running" || reads != 1 {
			t.Fatalf("got (%q, %v, %v, reads=%d), want (running, false, nil, reads=1)", val, interrupted, err, reads)
		}
	})

	t.Run("double-read race closes exit between read and ActiveUnits", func(t *testing.T) {
		rec := &recordingRunner{} // empty ActiveUnits output
		reads := 0
		val, interrupted, err := ObserveDetached(context.Background(), Runner{Sys: rec}, unit,
			func() (string, error) {
				reads++
				if reads == 1 {
					return "running", nil
				}
				return "completed", nil
			},
			isRunning,
		)
		if err != nil || interrupted || val != "completed" || reads != 2 {
			t.Fatalf("got (%q, %v, %v, reads=%d), want (completed, false, nil, reads=2)", val, interrupted, err, reads)
		}
	})

	t.Run("absent unit still running reports interrupted", func(t *testing.T) {
		rec := &recordingRunner{}
		reads := 0
		val, interrupted, err := ObserveDetached(context.Background(), Runner{Sys: rec}, unit,
			func() (string, error) {
				reads++
				return "running", nil
			},
			isRunning,
		)
		if err != nil || !interrupted || val != "running" || reads != 2 {
			t.Fatalf("got (%q, %v, %v, reads=%d), want (running, true, nil, reads=2)", val, interrupted, err, reads)
		}
	})

	t.Run("ActiveUnits error propagates", func(t *testing.T) {
		wantErr := errors.New("dbus error")
		rec := &recordingRunner{
			fn: func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
				return sys.Result{}, wantErr
			},
		}
		_, _, err := ObserveDetached(context.Background(), Runner{Sys: rec}, unit,
			func() (string, error) { return "running", nil },
			isRunning,
		)
		if !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	})
}

func TestRunID(t *testing.T) {
	id, err := NewRunID()
	if err != nil {
		t.Fatalf("NewRunID: %v", err)
	}
	if !ValidRunID(id) {
		t.Fatalf("ValidRunID(%q) = false", id)
	}
	for _, bad := range []string{"", "0123456789abcde", "0123456789abcdef0", "0123456789ABCDEF", "zzzzzzzzzzzzzzzz"} {
		if ValidRunID(bad) {
			t.Fatalf("ValidRunID(%q) = true, want false", bad)
		}
	}
}

func TestScheduleTimer(t *testing.T) {
	rec := &recordingRunner{
		fn: func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
			if cmd.Name == "systemctl" {
				return sys.Result{}, errors.New("no matching units")
			}
			return sys.Result{}, nil
		},
	}
	_, err := (Runner{Sys: rec}).ScheduleTimer(context.Background(), TimerSpec{
		UnitPrefix: "meow-nginx-tz-restart-",
		UnitID:     "abc",
		OnActive:   3 * time.Second,
		Coalesce:   true,
		Command:    []string{"/bin/sh", "-c", "systemctl try-restart nginx"},
	})
	if err != nil {
		t.Fatalf("ScheduleTimer: %v", err)
	}
	if len(rec.cmds) != 2 {
		t.Fatalf("cmds = %d, want 2", len(rec.cmds))
	}
	if got := rec.cmds[0].String(); got != "systemctl stop meow-nginx-tz-restart-*.timer" {
		t.Fatalf("cmd[0] = %q", got)
	}
	wantRun := "systemd-run --quiet --collect --unit=meow-nginx-tz-restart-abc --on-active=3s --timer-property=RemainAfterElapsed=no -- /bin/sh -c systemctl try-restart nginx"
	if got := rec.cmds[1].String(); got != wantRun {
		t.Fatalf("cmd[1] = %q, want %q", got, wantRun)
	}

	rec.cmds = nil
	if _, err := (Runner{Sys: rec}).ScheduleTimer(context.Background(), TimerSpec{
		UnitPrefix: "meow-nginx-tz-restart-",
		UnitID:     "def",
		OnActive:   5 * time.Minute,
		Coalesce:   false,
		Command:    []string{"/bin/true"},
	}); err != nil {
		t.Fatalf("ScheduleTimer no-coalesce: %v", err)
	}
	wantFiveMin := "systemd-run --quiet --collect --unit=meow-nginx-tz-restart-def --on-active=300s --timer-property=RemainAfterElapsed=no -- /bin/true"
	if len(rec.cmds) != 1 || rec.cmds[0].String() != wantFiveMin {
		t.Fatalf("cmds = %v, want %q", rec.cmds, wantFiveMin)
	}
}

func TestSystemdDuration(t *testing.T) {
	if got := systemdDuration(5 * time.Minute); got != "300s" {
		t.Fatalf("5m = %q, want 300s", got)
	}
	if got := systemdDuration(3 * time.Second); got != "3s" {
		t.Fatalf("3s = %q, want 3s", got)
	}
	if got := systemdDuration(500 * time.Millisecond); got != "500000us" {
		t.Fatalf("500ms = %q, want 500000us", got)
	}
}

func TestLineWriterAndRedaction(t *testing.T) {
	var out bytes.Buffer
	w := NewRedactingLineWriter(&out)
	_, _ = io.WriteString(w, "progress 50%\rprogress 100%\nE: https://user:secret@example.com/repo failed\npartial")
	w.Flush()
	w.Flush() // idempotent

	want := "progress 50%\nprogress 100%\nE: https://***@example.com/repo failed\npartial\n"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}

	// Verify line length cap.
	var lines []string
	lw := &LineWriter{OnLine: func(s string) { lines = append(lines, s) }}
	_, _ = lw.Write([]byte(strings.Repeat("x", maxLineLength+100) + "\n"))
	if len(lines) != 1 || len(lines[0]) != maxLineLength {
		t.Fatalf("lines = %d (len=%d), want 1 line capped at %d", len(lines), len(lines[0]), maxLineLength)
	}

	if got := RedactURLAuth("https://example.com/plain"); got != "https://example.com/plain" {
		t.Fatalf("RedactURLAuth modified plain URL: %q", got)
	}
}
