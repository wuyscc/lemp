package errs

import (
	"errors"
	"fmt"
	"testing"
)

func TestErrorFormattingAndUnwrap(t *testing.T) {
	sentinel := errors.New("boom")

	tests := []struct {
		name string
		err  *Error
		want string
	}{
		{name: "code and message", err: NewError(KindNotFound, "not_found", "missing item"), want: "not_found: missing item"},
		{name: "message only", err: &Error{Kind: KindConflict, Message: "already exists"}, want: "already exists"},
		{name: "wrapped err only", err: Wrap(KindIO, "", "", sentinel), want: "boom"},
		{name: "code only", err: NewError(KindBusy, "busy", ""), want: "busy"},
		{name: "empty", err: &Error{Kind: KindExecution}, want: "domain error"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.Error(); got != tc.want {
				t.Fatalf("Error() = %q, want %q", got, tc.want)
			}
		})
	}

	wrapped := fmt.Errorf("outer: %w", Wrap(KindValidation, "", "bad", sentinel))
	if !errors.Is(wrapped, sentinel) {
		t.Fatal("expected errors.Is to match wrapped sentinel")
	}
	if !IsKind(wrapped, KindValidation) {
		t.Fatal("expected IsKind to match KindValidation")
	}
	if IsKind(wrapped, KindConflict) {
		t.Fatal("expected IsKind not to match KindConflict")
	}
	if _, ok := ErrKind(sentinel); ok {
		t.Fatal("expected ErrKind on plain error to return false")
	}
}

func TestFieldAndValidationErr(t *testing.T) {
	fe := FieldErr("port", "must be valid")
	if fe.Kind != KindValidation || fe.Code != "validation_failed" || len(fe.Fields) != 1 || fe.Fields[0].Field != "port" {
		t.Fatalf("unexpected FieldErr: %+v", fe)
	}

	ve := ValidationErr(FieldError{Field: "a", Message: "m1"}, FieldError{Field: "b", Message: "m2"})
	if ve.Kind != KindValidation || len(ve.Fields) != 2 {
		t.Fatalf("unexpected ValidationErr: %+v", ve)
	}
}
