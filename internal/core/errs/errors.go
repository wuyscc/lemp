// Package errs defines shared domain error types and classification kinds
// used across core and panel services without HTTP or RPC coupling.
package errs

import "errors"

// ErrorKind classifies domain errors without HTTP or RPC status codes.
type ErrorKind int

const (
	KindNotFound ErrorKind = iota + 1
	KindConflict
	KindValidation
	KindUnavailable
	KindBadGateway
	KindBusy
	KindTimeout
	KindIO
	KindExecution
)

// FieldError describes a validation error on a specific input field.
type FieldError struct {
	Field   string
	Message string
}

// Error is a classified domain error returned by core and panel services.
type Error struct {
	Kind    ErrorKind
	Code    string
	Message string
	Fields  []FieldError
	Err     error
}

func (e *Error) Error() string {
	switch {
	case e.Code != "" && e.Message != "":
		return e.Code + ": " + e.Message
	case e.Message != "":
		return e.Message
	case e.Err != nil:
		return e.Err.Error()
	case e.Code != "":
		return e.Code
	default:
		return "domain error"
	}
}

func (e *Error) Unwrap() error {
	return e.Err
}

// NewError builds a domain error with the given kind, code, and message.
func NewError(kind ErrorKind, code, msg string) *Error {
	return &Error{Kind: kind, Code: code, Message: msg}
}

// Wrap builds a domain error wrapping an underlying error.
func Wrap(kind ErrorKind, code, msg string, err error) *Error {
	return &Error{Kind: kind, Code: code, Message: msg, Err: err}
}

// FieldErr builds a validation domain error for a single field.
func FieldErr(field, message string) *Error {
	return &Error{
		Kind:    KindValidation,
		Code:    "validation_failed",
		Message: "validation failed",
		Fields:  []FieldError{{Field: field, Message: message}},
	}
}

// ValidationErr builds a validation domain error from a slice of field errors.
func ValidationErr(fields ...FieldError) *Error {
	return &Error{
		Kind:    KindValidation,
		Code:    "validation_failed",
		Message: "validation failed",
		Fields:  fields,
	}
}

// ErrKind extracts the ErrorKind if err wraps a *Error.
func ErrKind(err error) (ErrorKind, bool) {
	var de *Error
	if errors.As(err, &de) {
		return de.Kind, true
	}
	return 0, false
}

// IsKind reports whether err wraps a *Error with the given kind.
func IsKind(err error, kind ErrorKind) bool {
	k, ok := ErrKind(err)
	return ok && k == kind
}
