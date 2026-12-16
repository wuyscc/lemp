// Package hostunit runs transient systemd units and streams or redacts their output.
package hostunit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"meow/internal/core/sys"
)

const (
	defaultStopTimeout = 15 * time.Second
	maxLineLength      = 8192
)

// Runner executes transient systemd units and queries unit state via a sys.Runner.
type Runner struct {
	Sys sys.Runner // defaults to sys.Exec{} when nil
	Env []string   // optional environment passed to systemd-run and systemctl
}

func (r Runner) sysRunner() sys.Runner {
	if r.Sys != nil {
		return r.Sys
	}
	return sys.Exec{}
}

// UnitSpec describes a transient systemd service unit to run via systemd-run.
type UnitSpec struct {
	Unit         string        // optional --unit=<Unit>
	ServiceType  string        // optional --service-type=<ServiceType>
	RuntimeMax   time.Duration // if > 0, sets --property=RuntimeMaxSec=<us>us
	TimeoutStop  time.Duration // if > 0, sets --property=TimeoutStopSec=<dur>
	Properties   []string      // additional --property=KEY=VALUE options
	StopOnCancel bool          // for RunSync: stop Unit via systemctl when ctx is cancelled
	StopTimeout  time.Duration // timeout for stopping Unit on cancel; defaults to 15s
	Stdout       io.Writer     // optional streaming stdout writer
	Stderr       io.Writer     // optional streaming stderr writer
	Env          []string      // optional --setenv=KEY=VALUE passed to the transient unit
	Command      []string      // command and arguments to run in the unit
}

func (s UnitSpec) systemdRunArgs(sync bool) []string {
	var args []string
	if sync {
		args = []string{"--wait", "--pipe", "--collect", "--quiet"}
	} else {
		args = []string{"--collect", "--quiet"}
	}
	if s.ServiceType != "" {
		args = append(args, "--service-type="+s.ServiceType)
	}
	if s.Unit != "" {
		args = append(args, "--unit="+s.Unit)
	}
	if s.RuntimeMax > 0 {
		args = append(args, fmt.Sprintf("--property=RuntimeMaxSec=%dus", max(1, s.RuntimeMax.Microseconds())))
	}
	if s.TimeoutStop > 0 {
		args = append(args, fmt.Sprintf("--property=TimeoutStopSec=%s", systemdDuration(s.TimeoutStop)))
	}
	for _, property := range s.Properties {
		args = append(args, "--property="+property)
	}
	for _, kv := range s.Env {
		args = append(args, "--setenv="+kv)
	}
	return append(args, s.Command...)
}

// RunSync runs a transient unit synchronously with --wait --pipe --collect --quiet.
// When StopOnCancel is true and ctx is cancelled, it stops the named unit using
// a detached timeout; otherwise the unit is left running.
func (r Runner) RunSync(ctx context.Context, spec UnitSpec) (sys.Result, error) {
	cmd := sys.Cmd{
		Name:   "systemd-run",
		Args:   spec.systemdRunArgs(true),
		Stdout: spec.Stdout,
		Stderr: spec.Stderr,
		Env:    r.Env,
	}
	res, err := r.sysRunner().Run(ctx, cmd)
	if ctx.Err() != nil && spec.StopOnCancel && spec.Unit != "" {
		timeout := spec.StopTimeout
		if timeout <= 0 {
			timeout = defaultStopTimeout
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		if _, stopErr := r.sysRunner().Run(cleanup, sys.Cmd{
			Name: "systemctl",
			Args: []string{"stop", spec.Unit},
			Env:  r.Env,
		}); stopErr != nil {
			return res, errors.Join(ctx.Err(), fmt.Errorf("stop unit %s: %w", spec.Unit, stopErr))
		}
		return res, ctx.Err()
	}
	return res, err
}

// Start launches a detached transient unit with --collect --quiet and returns
// once systemd has queued it.
func (r Runner) Start(ctx context.Context, spec UnitSpec) (sys.Result, error) {
	return r.sysRunner().Run(ctx, sys.Cmd{
		Name: "systemd-run",
		Args: spec.systemdRunArgs(false),
		Env:  r.Env,
	})
}

// ActiveUnits returns the names of activating, active, or deactivating service
// units matching pattern.
func (r Runner) ActiveUnits(ctx context.Context, pattern string) ([]string, error) {
	res, err := r.sysRunner().Run(ctx, sys.Cmd{
		Name: "systemctl",
		Args: []string{"list-units", "--type=service", "--state=activating,active,deactivating", "--no-legend", "--plain", pattern},
		Env:  r.Env,
	})
	if err != nil {
		return nil, err
	}
	var units []string
	for line := range strings.SplitSeq(string(res.Stdout), "\n") {
		if fields := strings.Fields(line); len(fields) > 0 {
			units = append(units, fields[0])
		}
	}
	return units, nil
}

// ObserveDetached reads a detached job's persisted state and reconciles a
// running record against systemd's live unit list. If the unit is absent, it
// re-reads once to close the race where the worker flushed its final receipt
// between the first read and ActiveUnits.
func ObserveDetached[T any](ctx context.Context, r Runner, unit string, read func() (T, error), isRunning func(T) bool) (value T, interrupted bool, err error) {
	value, err = read()
	if err != nil || !isRunning(value) {
		return value, false, err
	}
	units, err := r.ActiveUnits(ctx, unit)
	if err != nil {
		var zero T
		return zero, false, err
	}
	if slices.Contains(units, unit) {
		return value, false, nil
	}
	value, err = read()
	if err != nil {
		var zero T
		return zero, false, err
	}
	return value, isRunning(value), nil
}

// ValidRunID reports whether id is an 8-byte lowercase hex run identifier.
func ValidRunID(id string) bool {
	if len(id) != 16 || id != strings.ToLower(id) {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

// NewRunID generates a random 8-byte lowercase hex run identifier.
func NewRunID() (string, error) {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(random[:]), nil
}

// TimerSpec describes a transient systemd timer unit.
type TimerSpec struct {
	UnitPrefix string        // prefix for unit name and coalescing stop glob
	UnitID     string        // suffix appended to UnitPrefix for --unit
	OnActive   time.Duration // delay before firing (--on-active)
	Coalesce   bool          // if true, stops any pending <UnitPrefix>*.timer first
	Command    []string      // command and arguments passed after "--"
}

// ScheduleTimer starts a transient systemd timer unit, optionally stopping any
// still-pending timers with the same UnitPrefix first.
func (r Runner) ScheduleTimer(ctx context.Context, spec TimerSpec) (sys.Result, error) {
	if spec.Coalesce && spec.UnitPrefix != "" {
		_, _ = r.sysRunner().Run(ctx, sys.Cmd{
			Name: "systemctl",
			Args: []string{"stop", spec.UnitPrefix + "*.timer"},
			Env:  r.Env,
		})
	}
	args := []string{"--quiet", "--collect"}
	if unit := spec.UnitPrefix + spec.UnitID; unit != "" {
		args = append(args, "--unit="+unit)
	}
	if spec.OnActive > 0 {
		args = append(args, "--on-active="+systemdDuration(spec.OnActive), "--timer-property=RemainAfterElapse=no")
	}
	args = append(args, "--")
	args = append(args, spec.Command...)
	res, err := r.sysRunner().Run(ctx, sys.Cmd{
		Name: "systemd-run",
		Args: args,
		Env:  r.Env,
	})
	if err != nil {
		if detail := CompactDiagnostic(string(res.Stderr)); detail != "" {
			return res, fmt.Errorf("%w: %s", err, detail)
		}
	}
	return res, err
}

// systemdDuration formats a positive duration as a single-unit systemd.time(7)
// timespan (seconds when whole, otherwise microseconds). Go's Duration.String()
// emits compound forms like "5m0s" that systemd's parse_sec rejects.
func systemdDuration(d time.Duration) string {
	if d%time.Second == 0 {
		return fmt.Sprintf("%ds", d/time.Second)
	}
	return fmt.Sprintf("%dus", max(1, d.Microseconds()))
}

// urlAuthPattern matches userinfo in URLs such as APT repository or proxy URLs.
var urlAuthPattern = regexp.MustCompile(`://[^/\s]+@`)

// RedactURLAuth replaces userinfo in URLs with "://***@".
func RedactURLAuth(s string) string {
	return urlAuthPattern.ReplaceAllString(s, "://***@")
}

// CompactDiagnostic makes command output safe for a bounded journal entry.
func CompactDiagnostic(s string) string {
	s = strings.Join(strings.Fields(RedactURLAuth(s)), " ")
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
	return fmt.Sprintf("%.512s", s)
}

// LineWriter splits written bytes into lines on '\n' or '\r' (for progress
// output) and invokes OnLine for each line. Call Flush to emit any trailing
// partial line.
type LineWriter struct {
	OnLine func(string)
	buf    []byte
}

// Write implements io.Writer.
func (w *LineWriter) Write(p []byte) (int, error) {
	for _, b := range p {
		if b == '\n' || b == '\r' {
			w.Flush()
			continue
		}
		if len(w.buf) < maxLineLength {
			w.buf = append(w.buf, b)
		}
	}
	return len(p), nil
}

// Flush emits any buffered partial line.
func (w *LineWriter) Flush() {
	if len(w.buf) > 0 {
		if w.OnLine != nil {
			w.OnLine(string(w.buf))
		}
		w.buf = w.buf[:0]
	}
}

// NewRedactingLineWriter returns a LineWriter that writes each line with URL
// credentials redacted to out.
func NewRedactingLineWriter(out io.Writer) *LineWriter {
	return &LineWriter{
		OnLine: func(line string) {
			fmt.Fprintln(out, RedactURLAuth(line))
		},
	}
}
