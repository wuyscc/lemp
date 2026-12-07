package server

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"meow/internal/panel/api"
)

type recorder struct{ calls []string }

func (r *recorder) do(name string, err error) func() error {
	return func() error { r.calls = append(r.calls, "do "+name); return err }
}

func (r *recorder) undo(name string, err error) func(context.Context) error {
	return func(context.Context) error { r.calls = append(r.calls, "undo "+name); return err }
}

func TestRunStepsSuccessRunsForwardOnly(t *testing.T) {
	var r recorder
	err := runSteps(context.Background(), []step{
		{name: "a", do: r.do("a", nil), undo: r.undo("a", nil)},
		{name: "b", do: r.do("b", nil), undo: r.undo("b", nil)},
	})
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if want := []string{"do a", "do b"}; !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %v, want %v", r.calls, want)
	}
}

func TestRunStepsFailureUndoesCompletedInReverse(t *testing.T) {
	var r recorder
	boom := errors.New("boom")
	err := runSteps(context.Background(), []step{
		{name: "a", do: r.do("a", nil), undo: r.undo("a", nil)},
		{name: "b", do: r.do("b", nil)}, // no inverse
		{name: "c", do: r.do("c", nil), undo: r.undo("c", nil)},
		{name: "d", do: r.do("d", boom), undo: r.undo("d", nil)}, // failed, no partial inverse
		{name: "e", do: r.do("e", nil)},
	})
	if err != boom {
		t.Fatalf("err = %v, want the failing step's error unchanged", err)
	}
	want := []string{"do a", "do b", "do c", "do d", "undo c", "undo a"}
	if !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %v, want %v", r.calls, want)
	}
}

func TestRunStepsPartialInverseCoversFailedStep(t *testing.T) {
	var r recorder
	boom := errors.New("boom")
	err := runSteps(context.Background(), []step{
		{name: "a", do: r.do("a", nil), undo: r.undo("a", nil)},
		{name: "b", do: r.do("b", boom), undo: r.undo("b", nil), undoFailed: true},
	})
	if err != boom {
		t.Fatalf("err = %v", err)
	}
	if want := []string{"do a", "do b", "undo b", "undo a"}; !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %v, want %v", r.calls, want)
	}
}

func TestRunStepsInverseFailureIsNamedAndDoesNotStopUndo(t *testing.T) {
	var r recorder
	boom, bad := errors.New("boom"), errors.New("undo broke")
	err := runSteps(context.Background(), []step{
		{name: "a", do: r.do("a", nil), undo: r.undo("a", nil)},
		{name: "b of shop", do: r.do("b", nil), undo: r.undo("b", bad)},
		{name: "c", do: r.do("c", boom)},
	})
	var ae *api.Error
	if !errors.As(err, &ae) || ae.Status != 500 || !strings.Contains(ae.Message, "rollback did not finish") || !strings.Contains(ae.Message, "b of shop") {
		t.Fatalf("err = %v, want a 500 naming the unfinished rollback", err)
	}
	if want := []string{"do a", "do b", "do c", "undo b", "undo a"}; !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %v, want %v", r.calls, want)
	}
}

func TestRunStepsInverseFailureKeepsAPIErrorStatusAndCode(t *testing.T) {
	var r recorder
	forward := api.Err(422, "nginx_test_failed", "rejected")
	err := runSteps(context.Background(), []step{
		{name: "a", do: r.do("a", nil), undo: r.undo("a", errors.New("x"))},
		{name: "b", do: r.do("b", forward)},
	})
	var ae *api.Error
	if !errors.As(err, &ae) || ae.Status != 422 || ae.Code != "nginx_test_failed" || !strings.HasPrefix(ae.Message, "rejected") || !strings.Contains(ae.Message, "rollback did not finish") {
		t.Fatalf("err = %v", err)
	}
}

// After the forward context timed out or was cancelled the inverses still run.
func TestRunStepsUndoRunsAfterForwardContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var undoCtxErr error
	ran := false
	err := runSteps(ctx, []step{
		{name: "a", do: func() error { return nil }, undo: func(c context.Context) error {
			ran, undoCtxErr = true, c.Err()
			return c.Err()
		}},
		{name: "b", do: func() error { return errors.New("deadline exceeded") }},
	})
	if !ran || undoCtxErr != nil {
		t.Fatalf("undo ran=%v ctx err=%v", ran, undoCtxErr)
	}
	if err == nil || strings.Contains(err.Error(), "rollback did not finish") {
		t.Fatalf("err = %v", err)
	}
}
