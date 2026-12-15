package hostsecurity

import "meow/internal/core/errs"

// ErrorKind classifies hostsecurity failures without RPC or HTTP codes.
type ErrorKind = errs.ErrorKind

const (
	KindValidation = errs.KindValidation
	KindConflict   = errs.KindConflict
	KindExecution  = errs.KindExecution
)

// Error is a classified error returned by hostsecurity operations.
type Error = errs.Error

func validationError(msg string) error {
	return &errs.Error{Kind: errs.KindValidation, Message: msg}
}

func validationFieldError(field, msg string) error {
	return &errs.Error{
		Kind:    errs.KindValidation,
		Message: msg,
		Fields:  []errs.FieldError{{Field: field, Message: msg}},
	}
}

func validationSentinelError(field string, err error) error {
	return &errs.Error{
		Kind:    errs.KindValidation,
		Message: err.Error(),
		Fields:  []errs.FieldError{{Field: field, Message: err.Error()}},
		Err:     err,
	}
}

func conflictError(msg string) error {
	return &errs.Error{Kind: errs.KindConflict, Message: msg}
}

func notFoundError(msg string, err error) error {
	return &errs.Error{Kind: errs.KindNotFound, Message: msg, Err: err}
}

func ioError(err error) error {
	return &errs.Error{Kind: errs.KindIO, Message: err.Error(), Err: err}
}
