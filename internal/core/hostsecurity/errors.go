package hostsecurity

// ErrorKind classifies hostsecurity failures without RPC or HTTP codes.
type ErrorKind int

const (
	KindValidation ErrorKind = iota + 1
	KindConflict
	KindExecution
)

// Error is a classified error returned by hostsecurity operations.
type Error struct {
	Kind    ErrorKind
	Field   string
	Message string
	Err     error
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return "host security error"
}

func (e *Error) Unwrap() error {
	return e.Err
}

func validationError(msg string) error {
	return &Error{Kind: KindValidation, Message: msg}
}

func validationFieldError(field, msg string) error {
	return &Error{Kind: KindValidation, Field: field, Message: msg}
}

func validationSentinelError(field string, err error) error {
	return &Error{Kind: KindValidation, Field: field, Message: err.Error(), Err: err}
}

func conflictError(msg string) error {
	return &Error{Kind: KindConflict, Message: msg}
}
