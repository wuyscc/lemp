// Package sealedcfg provides shared domain errors and sealed-secret config
// helpers for panel services (such as backups and monitoring).
package sealedcfg

import "errors"

// ErrorKind classifies domain errors without HTTP status codes.
type ErrorKind int

const (
	KindNotFound ErrorKind = iota + 1
	KindConflict
	KindValidation
	KindUnavailable
	KindBadGateway
)

// FieldError describes a validation error on a specific input field.
type FieldError struct {
	Field   string
	Message string
}

// Error is a domain error returned by panel service methods.
type Error struct {
	Kind    ErrorKind
	Code    string
	Message string
	Fields  []FieldError
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// NewError builds a domain error with the given kind, code, and message.
func NewError(kind ErrorKind, code, msg string) *Error {
	return &Error{Kind: kind, Code: code, Message: msg}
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
