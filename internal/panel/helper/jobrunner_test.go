package helper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"meow/internal/core/sys"
	"meow/internal/panel/helper/rpc"
)

func TestJobRunnerSingleFlightAndList(t *testing.T) {
	r := newJobRunner()
	defer r.Close()

	started := make(chan struct{})
	release := make(chan struct{})
	id1, err := r.Start("status", "", time.Second, nil, func(ctx context.Context, out io.Writer) error {
		fmt.Fprintln(out, "hello")
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, nil)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !rpc.ValidJobID(id1) {
		t.Fatalf("invalid job id %q", id1)
	}
	<-started

	if _, err := r.Start("verify", "", time.Second, nil, func(context.Context, io.Writer) error { return nil }, nil); err == nil {
		t.Fatal("expected busy error")
	} else if he, ok := err.(*rpc.Error); !ok || he.Code != rpc.CodeBusy {
		t.Fatalf("got %v, want CodeBusy", err)
	}

	st, err := r.Status(id1, 0)
	if err != nil || st.State != rpc.ToolRunning || st.ExitCode != -1 || st.Output != "hello\n" {
		t.Fatalf("running status: %+v, err=%v", st, err)
	}

	close(release)
	r.Wait()

	st, err = r.Status(id1, 0)
	if err != nil || st.State != rpc.ToolOK || st.ExitCode != 0 || st.FinishedAt == nil {
		t.Fatalf("done status: %+v, err=%v", st, err)
	}

	// Retention cap: maxToolJobs, newest first.
	ids := []string{id1}
	for i := 0; i < maxToolJobs+2; i++ {
		id, err := r.Start("verify", "", time.Second, nil, func(context.Context, io.Writer) error { return nil }, nil)
		if err != nil {
			t.Fatalf("Start %d: %v", i, err)
		}
		ids = append(ids, id)
		r.Wait()
	}
	list := r.List()
	if len(list) != maxToolJobs {
		t.Fatalf("len(List()) = %d, want %d", len(list), maxToolJobs)
	}
	if list[0].ID != ids[len(ids)-1] {
		t.Fatalf("list[0].ID = %s, want newest %s", list[0].ID, ids[len(ids)-1])
	}
	if _, err := r.Status(id1, 0); err == nil {
		t.Fatal("expected evicted job to be not_found")
	} else if he, ok := err.(*rpc.Error); !ok || he.Code != rpc.CodeNotFound {
		t.Fatalf("got %v, want CodeNotFound", err)
	}
}

func TestJobRunnerStatusValidationAndOffsetClamping(t *testing.T) {
	r := newJobRunner()
	defer r.Close()

	if _, err := r.Status("../bad", 0); err == nil || err.(*rpc.Error).Code != rpc.CodeInvalidArgs {
		t.Fatalf("bad id: %v", err)
	}
	if _, err := r.Status("0123456789abcdef", -1); err == nil || err.(*rpc.Error).Code != rpc.CodeInvalidArgs {
		t.Fatalf("negative offset: %v", err)
	}
	if _, err := r.Status("0123456789abcdef", 0); err == nil || err.(*rpc.Error).Code != rpc.CodeNotFound {
		t.Fatalf("missing job: %v", err)
	}

	id, err := r.Start("status", "", time.Second, nil, func(_ context.Context, out io.Writer) error {
		fmt.Fprintln(out, "abc")
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Wait()

	st, err := r.Status(id, 999)
	if err != nil || st.Offset != 4 || st.NextOffset != 4 || st.Output != "" {
		t.Fatalf("clamped status: %+v, err=%v", st, err)
	}
}

func TestJobRunnerCleanLineAndMaxLine(t *testing.T) {
	if got := cleanLine("\x1b[31mhi\x1b[0m\t\x00\xff  "); got != "hi\t?" {
		t.Fatalf("cleanLine = %q, want %q", got, "hi\t?")
	}
	if got := cleanLine("   \t  "); got != "" {
		t.Fatalf("cleanLine(blank) = %q, want empty", got)
	}

	r := newJobRunner()
	defer r.Close()
	long := strings.Repeat("a", maxToolLine+500)
	id, err := r.Start("status", "", time.Second, nil, func(_ context.Context, out io.Writer) error {
		fmt.Fprintln(out, long)
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Wait()

	st, err := r.Status(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Output) != maxToolLine+1 {
		t.Fatalf("len(Output) = %d, want %d", len(st.Output), maxToolLine+1)
	}
}

func TestJobRunnerRingBufferTrimming(t *testing.T) {
	r := newJobRunner()
	defer r.Close()

	line := strings.Repeat("x", 99)
	id, err := r.Start("verify", "", 5*time.Second, nil, func(_ context.Context, out io.Writer) error {
		for i := 0; i < 5000; i++ {
			fmt.Fprintln(out, line)
		}
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Wait()

	st, err := r.Status(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Truncated || st.Offset == 0 || st.NextOffset != 5000*100 {
		t.Fatalf("unexpected truncation state: truncated=%v offset=%d next=%d", st.Truncated, st.Offset, st.NextOffset)
	}
	if len(st.Output) > toolOutputCap*5/4 || len(st.Output) < toolOutputCap {
		t.Fatalf("len(Output) = %d, out of expected cap range", len(st.Output))
	}
	if !strings.HasPrefix(st.Output, line) {
		t.Fatal("output not trimmed on a line boundary")
	}
}

func TestJobRunnerMaskingAndAddSecrets(t *testing.T) {
	r := newJobRunner()
	defer r.Close()

	id, err := r.Start(
		"wp_install", "wp.example.com", time.Second,
		[]string{"abc", "init-secret-1"},
		func(_ context.Context, out io.Writer) error {
			fmt.Fprintln(out, "short=abc init=init-secret-1 harvested=gen-secret-2")
			return nil
		},
		func() []rpc.ToolSecret {
			return []rpc.ToolSecret{{Label: "Generated", Value: "gen-secret-2"}}
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	r.Wait()

	st, err := r.Status(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(st.Output, "init-secret-1") || strings.Contains(st.Output, "gen-secret-2") {
		t.Fatalf("secret leaked in output: %q", st.Output)
	}
	if !strings.Contains(st.Output, "short=abc") {
		t.Fatalf("short (<4) value should not be masked: %q", st.Output)
	}
	if len(st.Secrets) != 1 || st.Secrets[0].Value != "gen-secret-2" {
		t.Fatalf("secrets = %+v", st.Secrets)
	}
	if again, err := r.Status(id, 0); err != nil || len(again.Secrets) != 0 {
		t.Fatalf("secrets delivered twice: %+v, err=%v", again.Secrets, err)
	}

	// Direct AddSecrets retroactive + future masking on a job.
	j := &job{}
	j.addLine("before late-secret-99")
	j.AddSecrets([]rpc.ToolSecret{{Label: "Late", Value: "late-secret-99"}})
	j.addLine("after late-secret-99")
	if strings.Contains(string(j.data), "late-secret-99") {
		t.Fatalf("late secret not masked: %q", string(j.data))
	}
}

func TestJobRunnerErrorsTimeoutAndClose(t *testing.T) {
	r := newJobRunner()
	defer r.Close()

	idExit, err := r.Start("verify", "", time.Second, nil, func(context.Context, io.Writer) error {
		return &sys.ExitError{Cmd: sys.Cmd{Name: "verify"}, Code: 7}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Wait()
	if st, err := r.Status(idExit, 0); err != nil || st.State != rpc.ToolFailed || st.ExitCode != 7 {
		t.Fatalf("exit error status: %+v, err=%v", st, err)
	}

	idGeneric, err := r.Start("verify", "", time.Second, nil, func(context.Context, io.Writer) error {
		return errors.New("boom")
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Wait()
	if st, err := r.Status(idGeneric, 0); err != nil || st.State != rpc.ToolFailed || st.ExitCode != 1 {
		t.Fatalf("generic error status: %+v, err=%v", st, err)
	}

	idTimeout, err := r.Start("verify", "", 20*time.Millisecond, nil, func(ctx context.Context, _ io.Writer) error {
		<-ctx.Done()
		return ctx.Err()
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Wait()
	if st, err := r.Status(idTimeout, 0); err != nil || st.State != rpc.ToolTimeout || st.ExitCode != -1 {
		t.Fatalf("timeout status: %+v, err=%v", st, err)
	}

	idClose, err := r.Start("verify", "", time.Second, nil, func(ctx context.Context, _ io.Writer) error {
		<-ctx.Done()
		return ctx.Err()
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	if st, err := r.Status(idClose, 0); err != nil || st.State != rpc.ToolFailed {
		t.Fatalf("closed status: %+v, err=%v", st, err)
	}
	if _, err := r.Start("verify", "", time.Second, nil, func(context.Context, io.Writer) error { return nil }, nil); err == nil || err.(*rpc.Error).Code != rpc.CodeBusy {
		t.Fatalf("post-close Start: %v, want CodeBusy", err)
	}
}

func TestJobRunnerCloseIsBounded(t *testing.T) {
	r := newJobRunner()
	r.closeWait = 50 * time.Millisecond
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	defer func() {
		close(release)
		<-finished
	}()
	if _, err := r.Start("verify", "", time.Hour, nil, func(context.Context, io.Writer) error {
		defer close(finished)
		close(started)
		<-release // ignores its ctx, like a child that does not die
		return nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	<-started
	begin := time.Now()
	if r.Close() {
		t.Fatal("Close reported the stuck job as finished")
	}
	if d := time.Since(begin); d > time.Second {
		t.Fatalf("Close took %v, want about %v", d, r.closeWait)
	}
	if _, err := r.Start("verify", "", time.Second, nil, func(context.Context, io.Writer) error { return nil }, nil); err == nil || err.(*rpc.Error).Code != rpc.CodeBusy {
		t.Fatalf("post-close Start: %v, want CodeBusy", err)
	}
}

func TestJobRunnerCloseReturnsWhenJobStops(t *testing.T) {
	r := newJobRunner()
	started := make(chan struct{})
	if _, err := r.Start("verify", "", time.Hour, nil, func(ctx context.Context, _ io.Writer) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}, nil); err != nil {
		t.Fatal(err)
	}
	<-started
	begin := time.Now()
	if !r.Close() {
		t.Fatal("Close reported a cancelled job as still running")
	}
	if d := time.Since(begin); d > 5*time.Second {
		t.Fatalf("Close took %v", d)
	}
}
