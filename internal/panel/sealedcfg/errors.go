// Package sealedcfg provides shared domain errors and sealed-secret config
// helpers for panel services (such as backups and monitoring).
package sealedcfg

import "meow/internal/core/errs"

// ErrorKind classifies domain errors without HTTP status codes.
type ErrorKind = errs.ErrorKind

const (
	KindNotFound    = errs.KindNotFound
	KindConflict    = errs.KindConflict
	KindValidation  = errs.KindValidation
	KindUnavailable = errs.KindUnavailable
	KindBadGateway  = errs.KindBadGateway
)

// FieldError describes a validation error on a specific input field.
type FieldError = errs.FieldError

// Error is a domain error returned by panel service methods.
type Error = errs.Error

// NewError builds a domain error with the given kind, code, and message.
func NewError(kind ErrorKind, code, msg string) *Error {
	return errs.NewError(kind, code, msg)
}

// FieldErr builds a validation domain error for a single field.
func FieldErr(field, message string) *Error {
	return errs.FieldErr(field, message)
}

// ValidationErr builds a validation domain error from a slice of field errors.
func ValidationErr(fields ...FieldError) *Error {
	return errs.ValidationErr(fields...)
}

// ErrKind extracts the ErrorKind if err wraps a *Error.
func ErrKind(err error) (ErrorKind, bool) {
	return errs.ErrKind(err)
}

// IsKind reports whether err wraps a *Error with the given kind.
func IsKind(err error, kind ErrorKind) bool {
	return errs.IsKind(err, kind)
}
