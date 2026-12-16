package hostsecurity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"meow/internal/core/hostunit"
)

const (
	clamRunsDir   = clamStateDir + "/runs"
	clamOutputCap = 256 << 10
	clamRunLimit  = 20
)

type clamRun struct {
	Kind       string     `json:"kind"`
	Domain     string     `json:"domain,omitempty"`
	State      string     `json:"state"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

type ClamAVConsole struct {
	Kind       string
	Domain     string
	State      string
	StartedAt  time.Time
	FinishedAt *time.Time
	Output     string
	Offset     int64
	NextOffset int64
	Truncated  bool
	Reports    []ClamAVReportSummary
}

func clamRunFile(id string) string { return clamRunsDir + "/" + id + ".json" }
func clamRunLog(id string) string  { return clamRunsDir + "/" + id + ".log" }

func (c clamManager) prepareClamRun(kind, domain string) (string, error) {
	if err := c.ensureClamStateDir(); err != nil {
		return "", fmt.Errorf("prepare ClamAV state directory: %w", err)
	}
	if err := os.MkdirAll(c.path(clamRunsDir), 0700); err != nil {
		return "", err
	}
	if err := c.pruneClamRuns(); err != nil {
		return "", err
	}
	id, err := hostunit.NewRunID()
	if err != nil {
		return "", err
	}
	return id, c.writeClamRun(id, clamRun{Kind: kind, Domain: domain, State: clamJobRunning, StartedAt: time.Now().UTC()})
}

// Admission holds the launch lock and has checked that no console unit is
// active. Retain the latest referenced job of each kind within the history
// limit so the job list can always follow its reference.
func (c clamManager) pruneClamRuns() error {
	entries, err := os.ReadDir(c.path(clamRunsDir))
	if err != nil {
		return err
	}
	var records []os.FileInfo
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !entry.Type().IsRegular() || !hostunit.ValidRunID(id) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		records = append(records, info)
	}
	slices.SortFunc(records, func(a, b os.FileInfo) int { return b.ModTime().Compare(a.ModTime()) })
	if len(records) < clamRunLimit {
		return nil
	}
	protected := make(map[string]bool, 3)
	for _, kind := range []string{clamInstall, clamUpdate, clamScan} {
		job, err := c.readClamJob(kind)
		if err != nil {
			return err
		}
		if job.ID != "" {
			protected[job.ID] = true
		}
	}
	remove := len(records) - clamRunLimit + 1
	for i := len(records) - 1; i >= 0 && remove > 0; i-- {
		record := records[i]
		id := strings.TrimSuffix(record.Name(), ".json")
		if protected[id] {
			continue
		}
		if err := c.remove(clamRunLog(id)); err != nil {
			return err
		}
		if err := c.remove(clamRunFile(id)); err != nil {
			return err
		}
		remove--
	}
	return nil
}

func (c clamManager) writeClamRun(id string, run clamRun) error {
	body, err := json.Marshal(run)
	if err != nil {
		return err
	}
	return c.write(clamRunFile(id), body, 0600)
}

func (c clamManager) readClamRun(id string) (clamRun, error) {
	var run clamRun
	if !hostunit.ValidRunID(id) {
		return run, os.ErrNotExist
	}
	body, err := os.ReadFile(c.path(clamRunFile(id)))
	if err != nil {
		return run, err
	}
	if err := json.Unmarshal(body, &run); err != nil {
		return run, err
	}
	if run.Kind != clamInstall && run.Kind != clamUpdate && run.Kind != clamScan {
		return run, fmt.Errorf("invalid ClamAV console job kind %q", run.Kind)
	}
	return run, nil
}

func (c clamManager) observeClamRun(ctx context.Context, id string) (clamRun, error) {
	run, err := c.readClamRun(id)
	if err != nil || run.State != clamJobRunning {
		return run, err
	}
	run, interrupted, err := hostunit.ObserveDetached(
		ctx,
		hostunit.Runner{Sys: c.Runner},
		clamUnit(run.Kind, id),
		func() (clamRun, error) { return c.readClamRun(id) },
		func(r clamRun) bool { return r.State == clamJobRunning },
	)
	if err != nil {
		return clamRun{}, err
	}
	if interrupted {
		run.State = "interrupted"
		now := time.Now().UTC()
		run.FinishedAt = &now
	}
	return run, nil
}

func (m Manager) ClamAVConsoleJob(ctx context.Context, id string, offset int64) (ClamAVConsole, error) {
	return m.clam().consoleJob(ctx, id, offset)
}

func (c clamManager) consoleJob(ctx context.Context, id string, offset int64) (ClamAVConsole, error) {
	if !hostunit.ValidRunID(id) || offset < 0 {
		return ClamAVConsole{}, validationError("invalid job or offset")
	}
	run, err := c.observeClamRun(ctx, id)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ClamAVConsole{}, notFoundError("no such ClamAV job", err)
		}
		return ClamAVConsole{}, ioError(err)
	}
	out, err := os.ReadFile(c.path(clamRunLog(id)))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return ClamAVConsole{}, ioError(err)
	}
	// While a write is in progress, return only complete lines so offsets
	// always fall on a UTF-8 boundary.
	out = out[:bytes.LastIndexByte(out, '\n')+1]
	offset = min(max(offset, 0), int64(len(out)))
	var reports []ClamAVReportSummary
	if run.Kind == clamScan {
		reports, err = c.clamReportSummaries(id)
		if err != nil {
			return ClamAVConsole{}, ioError(err)
		}
	}
	return ClamAVConsole{
		Kind: run.Kind, Domain: run.Domain, State: run.State, StartedAt: run.StartedAt, FinishedAt: run.FinishedAt,
		Output: string(out[offset:]), Offset: offset, NextOffset: int64(len(out)),
		Truncated: bytes.HasSuffix(out, []byte(clamOutputLimitLine)),
		Reports:   reports,
	}, nil
}

const clamOutputLimitLine = "[output limit reached]\n"

type clamConsoleKey struct{}

// ClamAVConsoleOutput is the sanitized line writer in a console worker.
func ClamAVConsoleOutput(ctx context.Context) io.Writer {
	w, _ := ctx.Value(clamConsoleKey{}).(*hostunit.LineWriter)
	if w == nil {
		return nil
	}
	return w
}

func clamProgress(ctx context.Context, message string) {
	if out := ClamAVConsoleOutput(ctx); out != nil {
		fmt.Fprintln(out, message)
	}
}

func clamRunState(ctx context.Context, err error) string {
	switch {
	case ctx.Err() != nil:
		return "interrupted"
	case err != nil:
		return "failed"
	default:
		return "completed"
	}
}

// RunClamAVConsoleJob belongs to the detached worker. The helper only admits
// jobs and reads their state, so restarting it cannot stop the worker.
func (m Manager) RunClamAVConsoleJob(ctx context.Context, id, kind, domain string, install func(context.Context) error) error {
	return m.clam().runConsoleJob(ctx, id, kind, domain, install)
}

func (c clamManager) runConsoleJob(ctx context.Context, id, kind, domain string, install func(context.Context) error) error {
	run, err := c.readClamRun(id)
	if err != nil {
		return err
	}
	if kind != run.Kind || domain != run.Domain || run.State != clamJobRunning || (kind == clamInstall && install == nil) {
		return errors.New("ClamAV console job does not match the admitted run")
	}
	f, err := os.OpenFile(c.path(clamRunLog(id)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	written := 0
	capped := false
	writer := &hostunit.LineWriter{OnLine: func(line string) {
		if capped {
			return
		}
		line = strings.Map(func(r rune) rune {
			if r == '\t' || unicode.IsPrint(r) {
				return r
			}
			return -1
		}, hostunit.RedactURLAuth(line)) + "\n"
		if written+len(line) > clamOutputCap-len(clamOutputLimitLine) {
			line = clamOutputLimitLine
			capped = true
		}
		n, _ := io.WriteString(f, line)
		written += n
	}}
	ctx = context.WithValue(ctx, clamConsoleKey{}, writer)
	// Publish the latest-job reference before the work. The by-ID record
	// alone owns the outcome; updating it needs no write to this reference.
	err = c.writeClamJob(ClamAVJob{Kind: kind, ID: id})
	if err == nil {
		err = c.runClamWork(ctx, kind, domain, id, func() error { return install(ctx) })
	}
	run.State = clamRunState(ctx, err)
	clamProgress(ctx, "ClamAV job "+run.State)
	writer.Flush()
	now := time.Now().UTC()
	run.FinishedAt = &now
	return errors.Join(err, ctx.Err(), f.Close(), c.writeClamRun(id, run))
}
