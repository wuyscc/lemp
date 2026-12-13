package helper

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"meow/internal/core/hostlock"
	"meow/internal/core/sys"
	"meow/internal/panel/helper/rpc"
)

const (
	toolOutputCap = 256 << 10 // retained output bytes (trimmed to this once a quarter over)
	maxToolJobs   = 20        // finished jobs kept for tools.list / tools.status
	maxToolLine   = 8192
	// jobCloseWait bounds how long Close waits for a cancelled job, so a job
	// that ignores its ctx cannot hold up a helper stop.
	jobCloseWait = 10 * time.Second
)

var ansiRe = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b[@-Z\\\\-_]")

type job struct {
	mu        sync.Mutex
	info      rpc.ToolJob
	data      []byte // retained output
	base      int64  // stream offset of data[0]
	masks     []string
	secrets   []rpc.ToolSecret // not yet handed out
	errorCode string
}

// jobError supplies a status code while preserving the job's output message.
type jobError struct {
	error
	code string
}

func (e *jobError) Unwrap() error { return e.error }

// jobRunner runs one streaming background job at a time and retains recent
// finished jobs and their ring-buffered output in memory.
type jobRunner struct {
	mu      sync.Mutex
	jobs    []*job // oldest first
	running bool
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	// closeWait bounds Close's wait for a cancelled job; tests shorten it.
	closeWait time.Duration
}

func newJobRunner() *jobRunner {
	ctx, cancel := context.WithCancel(context.Background())
	return &jobRunner{ctx: ctx, cancel: cancel, closeWait: jobCloseWait}
}

// Close cancels any running job, refuses new ones and waits up to closeWait
// for the job to finish. It reports whether the job finished in time; a job
// still running afterwards is abandoned, so the process can exit.
func (r *jobRunner) Close() bool {
	r.cancel()
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	t := time.NewTimer(r.closeWait)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

// Wait blocks until the currently running job, if any, finishes.
func (r *jobRunner) Wait() {
	r.wg.Wait()
}

func maskAll(line string, masks []string) string {
	for _, m := range masks {
		if len(m) >= 4 {
			line = strings.ReplaceAll(line, m, strings.Repeat("*", len(m))) // same length: offsets stay valid
		}
	}
	return line
}

func cleanLine(l string) string {
	l = ansiRe.ReplaceAllString(l, "")
	l = strings.ToValidUTF8(l, "?")
	l = strings.Map(func(r rune) rune {
		if r == '\t' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, l)
	return strings.TrimRight(l, " \t")
}

func (j *job) addLine(l string) {
	if l = cleanLine(l); l == "" {
		return
	}
	if len(l) > maxToolLine {
		l = l[:maxToolLine]
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.data = append(j.data, maskAll(l, j.masks)...)
	j.data = append(j.data, '\n')
	if over := len(j.data) - toolOutputCap; over > toolOutputCap/4 {
		if i := bytes.IndexByte(j.data[over:], '\n'); i >= 0 {
			over += i + 1
		}
		j.base += int64(over)
		j.data = append([]byte(nil), j.data[over:]...)
	}
}

// AddSecrets records secrets for one-shot delivery on Status and masks their
// values in both future lines and already-captured output.
func (j *job) AddSecrets(secs []rpc.ToolSecret) {
	if len(secs) == 0 {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, sec := range secs {
		j.secrets = append(j.secrets, sec)
		j.masks = append(j.masks, sec.Value)
		if len(sec.Value) >= 4 {
			j.data = bytes.ReplaceAll(j.data, []byte(sec.Value), bytes.Repeat([]byte("*"), len(sec.Value)))
		}
	}
}

func newJobID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Start launches fn as a single-flight background job. It returns rpc.CodeBusy
// if another job is already running or the runner has been closed.
func (r *jobRunner) Start(
	tool, domain string,
	timeout time.Duration,
	masks []string,
	fn func(ctx context.Context, out io.Writer) error,
	onOK func() []rpc.ToolSecret,
) (string, error) {
	return r.startWithID("", tool, domain, timeout, masks, fn, onOK)
}

func (r *jobRunner) startWithID(
	id, tool, domain string,
	timeout time.Duration,
	masks []string,
	fn func(ctx context.Context, out io.Writer) error,
	onOK func() []rpc.ToolSecret,
) (string, error) {
	r.mu.Lock()
	if r.running || r.ctx.Err() != nil {
		r.mu.Unlock()
		return "", errf(rpc.CodeBusy, "another tool is still running")
	}
	if id == "" {
		var err error
		id, err = newJobID()
		if err != nil {
			r.mu.Unlock()
			return "", errf(rpc.CodeInternal, err.Error())
		}
	} else {
		for _, j := range r.jobs {
			if j.info.ID == id {
				r.mu.Unlock()
				return "", errf(rpc.CodeConflict, "a tool job with this identity already exists")
			}
		}
	}
	j := &job{
		info:  rpc.ToolJob{ID: id, Tool: tool, Domain: domain, State: rpc.ToolRunning, ExitCode: -1, StartedAt: time.Now().UTC()},
		masks: slices.Clone(masks),
	}
	r.running = true
	r.jobs = append(r.jobs, j)
	if len(r.jobs) > maxToolJobs {
		r.jobs = r.jobs[len(r.jobs)-maxToolJobs:]
	}
	r.wg.Add(1)
	r.mu.Unlock()

	go func() {
		defer r.wg.Done()
		var ctx context.Context
		var cancel context.CancelFunc
		if timeout > 0 {
			ctx, cancel = context.WithTimeout(r.ctx, timeout)
		} else {
			ctx, cancel = context.WithCancel(r.ctx)
		}
		defer cancel()
		ctx = hostlock.WithOp(ctx, strings.TrimSpace("panel job "+tool+" "+domain))

		w := &lineWriter{on: j.addLine}
		err := fn(ctx, w)
		if err != nil {
			fmt.Fprintf(w, "%v\n", err)
		}
		w.Flush()

		state := rpc.ToolOK
		code := 0
		var errorCode string
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			state = rpc.ToolTimeout
			code = -1
		case err != nil:
			state = rpc.ToolFailed
			code = 1
			var failure *jobError
			if errors.As(err, &failure) {
				errorCode = failure.code
			}
			var ee *sys.ExitError
			if errors.As(err, &ee) && ee.Code >= 0 {
				code = ee.Code
			}
		}
		if state == rpc.ToolOK && onOK != nil {
			j.AddSecrets(onOK())
		}
		now := time.Now().UTC()
		j.mu.Lock()
		j.info.State, j.info.ExitCode, j.info.FinishedAt = state, code, &now
		j.errorCode = errorCode
		j.mu.Unlock()

		r.mu.Lock()
		r.running = false
		r.mu.Unlock()
	}()
	return id, nil
}

func (r *jobRunner) find(id string) *job {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, j := range r.jobs {
		if j.info.ID == id {
			return j
		}
	}
	return nil
}

// Status returns the job state, output starting at offset (clamped to the
// retained window), and one-shot secrets once the job has finished.
func (r *jobRunner) Status(id string, offset int64) (rpc.ToolStatusResult, error) {
	if !rpc.ValidJobID(id) || offset < 0 {
		return rpc.ToolStatusResult{}, errf(rpc.CodeInvalidArgs, "invalid job or offset")
	}
	j := r.find(id)
	if j == nil {
		return rpc.ToolStatusResult{}, errf(rpc.CodeNotFound, "no such job")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	res := rpc.ToolStatusResult{ToolJob: j.info, ErrorCode: j.errorCode, NextOffset: j.base + int64(len(j.data))}
	off := offset
	if off < j.base {
		off, res.Truncated = j.base, true
	}
	if off > res.NextOffset {
		off = res.NextOffset
	}
	res.Offset = off
	res.Output = string(j.data[off-j.base:])
	if j.info.State != rpc.ToolRunning && len(j.secrets) > 0 {
		res.Secrets, j.secrets = j.secrets, nil // handed out once
	}
	return res, nil
}

// List returns retained jobs newest-first.
func (r *jobRunner) List() []rpc.ToolJob {
	r.mu.Lock()
	defer r.mu.Unlock()
	jobs := make([]rpc.ToolJob, 0, len(r.jobs))
	for i := len(r.jobs) - 1; i >= 0; i-- {
		j := r.jobs[i]
		j.mu.Lock()
		jobs = append(jobs, j.info)
		j.mu.Unlock()
	}
	return jobs
}
