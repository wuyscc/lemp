package server

import (
	"errors"
	"reflect"
	"testing"
)

type recorder struct{ calls []string }

func (r *recorder) do(name string, err error) func() error {
	return func() error { r.calls = append(r.calls, "do "+name); return err }
}

func (r *recorder) undo(name string, err error) func() error {
	return func() error { r.calls = append(r.calls, "undo "+name); return err }
}

func TestRunStepsSuccessRunsForwardOnly(t *testing.T) {
	var r recorder
	failed, err := runSteps([]step{
		{name: "a", do: r.do("a", nil), undo: r.undo("a", nil)},
		{name: "b", do: r.do("b", nil), undo: r.undo("b", nil)},
	})
	if err != nil || failed != nil {
		t.Fatalf("err=%v failed=%v", err, failed)
	}
	if want := []string{"do a", "do b"}; !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %v, want %v", r.calls, want)
	}
}

func TestRunStepsFailureUndoesCompletedInReverse(t *testing.T) {
	var r recorder
	boom := errors.New("boom")
	_, err := runSteps([]step{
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
	_, err := runSteps([]step{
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

func TestRunStepsInverseFailureIsReportedAndDoesNotStopUndo(t *testing.T) {
	var r recorder
	boom, bad := errors.New("boom"), errors.New("undo broke")
	undoErrs, err := runSteps([]step{
		{name: "a", do: r.do("a", nil), undo: r.undo("a", nil)},
		{name: "b", do: r.do("b", nil), undo: r.undo("b", bad)},
		{name: "c", do: r.do("c", boom)},
	})
	if err != boom {
		t.Fatalf("err = %v", err)
	}
	if len(undoErrs) != 1 || !errors.Is(undoErrs[0], bad) {
		t.Fatalf("undoErrs = %v, want [undo broke]", undoErrs)
	}
	if want := []string{"do a", "do b", "do c", "undo b", "undo a"}; !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %v, want %v", r.calls, want)
	}
}
