package txplan

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type recorder struct{ calls []string }

func (r *recorder) do(name string, err error) func() error {
	return func() error { r.calls = append(r.calls, "do "+name); return err }
}

func (r *recorder) undo(name string, err error) func(context.Context) error {
	return func(context.Context) error { r.calls = append(r.calls, "undo "+name); return err }
}

type notedErr struct {
	msg  string
	note string
}

func (e *notedErr) Error() string { return e.msg + e.note }

func (e *notedErr) WithRollbackNote(note string) error {
	cp := *e
	cp.note += note
	return &cp
}

func TestRunSuccessRunsForwardOnly(t *testing.T) {
	var r recorder
	err := Run(context.Background(), []Step{
		{Name: "a", Do: r.do("a", nil), Undo: r.undo("a", nil)},
		{Name: "b", Do: r.do("b", nil), Undo: r.undo("b", nil)},
	}, nil)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if want := []string{"do a", "do b"}; !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %v, want %v", r.calls, want)
	}
}

func TestRunFailureUndoesCompletedInReverse(t *testing.T) {
	var r recorder
	boom := errors.New("boom")
	err := Run(context.Background(), []Step{
		{Name: "a", Do: r.do("a", nil), Undo: r.undo("a", nil)},
		{Name: "b", Do: r.do("b", nil)},
		{Name: "c", Do: r.do("c", nil), Undo: r.undo("c", nil)},
		{Name: "d", Do: r.do("d", boom), Undo: r.undo("d", nil)},
		{Name: "e", Do: r.do("e", nil)},
	}, nil)
	if err != boom {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	want := []string{"do a", "do b", "do c", "do d", "undo c", "undo a"}
	if !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %v, want %v", r.calls, want)
	}
}

func TestRunPartialInverseCoversFailedStep(t *testing.T) {
	var r recorder
	boom := errors.New("boom")
	err := Run(context.Background(), []Step{
		{Name: "a", Do: r.do("a", nil), Undo: r.undo("a", nil)},
		{Name: "b", Do: r.do("b", boom), Undo: r.undo("b", nil), UndoFailed: true},
	}, nil)
	if err != boom {
		t.Fatalf("err = %v", err)
	}
	if want := []string{"do a", "do b", "undo b", "undo a"}; !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %v, want %v", r.calls, want)
	}
}

func TestRunInverseFailureCallsOnIncompleteAndContinues(t *testing.T) {
	var r recorder
	boom, bad := errors.New("boom"), errors.New("undo broke")
	var gotCause error
	var gotNote string
	err := Run(context.Background(), []Step{
		{Name: "a", Do: r.do("a", nil), Undo: r.undo("a", nil)},
		{Name: "b of shop", Do: r.do("b", nil), Undo: r.undo("b", bad)},
		{Name: "c", Do: r.do("c", boom)},
	}, func(cause error, note string) error {
		gotCause = cause
		gotNote = note
		return errors.New("adapted:" + note)
	})
	if gotCause != boom || !strings.Contains(gotNote, "b of shop") || !strings.Contains(err.Error(), "adapted:") {
		t.Fatalf("err=%v cause=%v note=%q", err, gotCause, gotNote)
	}
	if want := []string{"do a", "do b", "do c", "undo b", "undo a"}; !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %v, want %v", r.calls, want)
	}
}

func TestRunInverseFailureUsesRollbackNoterBeforeAdapter(t *testing.T) {
	var r recorder
	adapterCalled := false
	forward := &notedErr{msg: "domain error."}
	err := Run(context.Background(), []Step{
		{Name: "step-x", Do: r.do("a", nil), Undo: r.undo("a", errors.New("undo fail"))},
		{Name: "step-y", Do: r.do("b", forward)},
	}, func(cause error, note string) error {
		adapterCalled = true
		return cause
	})
	if adapterCalled {
		t.Fatal("onIncomplete should not be called when error implements RollbackNoter")
	}
	var ne *notedErr
	if !errors.As(err, &ne) || !strings.Contains(ne.note, "step-x") {
		t.Fatalf("err = %v, want *notedErr with step-x note", err)
	}
}

func TestRunInverseFailureDefaultWrapWhenNoAdapter(t *testing.T) {
	boom := errors.New("boom")
	err := Run(context.Background(), []Step{
		{Name: "a", Do: func() error { return nil }, Undo: func(context.Context) error { return errors.New("x") }},
		{Name: "b", Do: func() error { return boom }},
	}, nil)
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "rollback did not finish") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunUndoRunsAfterForwardContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var undoCtxErr error
	ran := false
	err := Run(ctx, []Step{
		{Name: "a", Do: func() error { return nil }, Undo: func(c context.Context) error {
			ran, undoCtxErr = true, c.Err()
			return c.Err()
		}},
		{Name: "b", Do: func() error { return errors.New("deadline exceeded") }},
	}, nil)
	if !ran || undoCtxErr != nil {
		t.Fatalf("undo ran=%v ctx err=%v", ran, undoCtxErr)
	}
	if err == nil || strings.Contains(err.Error(), "rollback did not finish") {
		t.Fatalf("err = %v", err)
	}
}

func TestPlanMethodsAndErrorMapping(t *testing.T) {
	var calls []string
	defaultMapped := errors.New("default-mapped")
	customMapped := errors.New("custom-mapped")

	p := NewPlan(context.Background(), func(error) error { return defaultMapped }, nil)
	p.Do("do", func() error {
		calls = append(calls, "do")
		return nil
	}, func(context.Context) error {
		calls = append(calls, "undo-do")
		return nil
	})
	p.Call("call", func(context.Context) error {
		calls = append(calls, "call")
		return nil
	}, func(context.Context) error {
		calls = append(calls, "undo-call")
		return nil
	})
	p.CallReversible("rev", func(context.Context) error {
		calls = append(calls, "rev")
		return errors.New("raw")
	}, func(context.Context) error {
		calls = append(calls, "undo-rev")
		return nil
	})

	err := p.Run()
	if err != defaultMapped {
		t.Fatalf("err = %v, want %v", err, defaultMapped)
	}
	want := []string{"do", "call", "rev", "undo-rev", "undo-call", "undo-do"}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}

	p2 := NewPlan(context.Background(), func(error) error { return defaultMapped }, nil)
	p2.CallWithErr("custom", func(error) error { return customMapped }, func(context.Context) error {
		return errors.New("raw")
	}, nil)
	if err := p2.Run(); err != customMapped {
		t.Fatalf("err = %v, want %v", err, customMapped)
	}
}

func TestMutateResultProvidesDetachedDeadlineAndLock(t *testing.T) {
	var mu sync.Mutex
	got, err := MutateResult(&mu, time.Second, func(ctx context.Context) (string, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("expected deadline on mutate context")
		}
		if mu.TryLock() {
			t.Fatal("expected mu to be held during MutateResult")
		}
		return "ok", nil
	})
	if err != nil || got != "ok" {
		t.Fatalf("got=(%q, %v)", got, err)
	}
	if !mu.TryLock() {
		t.Fatal("expected mu to be unlocked after MutateResult")
	}
	mu.Unlock()

	if err := Mutate(&mu, 0, func(ctx context.Context) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("expected default deadline when timeout <= 0")
		}
		return nil
	}); err != nil {
		t.Fatalf("Mutate err=%v", err)
	}
}
