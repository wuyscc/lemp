package isolation

import "errors"

// Sentinel errors returned by account preparation and preserved across Remote.
var (
	ErrSiteFilesExist = errors.New("site directory is not empty")
	ErrUserTaken      = errors.New("user name is already taken")
	ErrUserMismatch   = errors.New("site account was already prepared with a different user")
)

// Exit codes emitted by "meow isolation account add" and decoded by Remote.
const (
	ExitSiteFilesExist = 10
	ExitUserTaken      = 11
	ExitUserMismatch   = 12
)

type sentinelError struct {
	sentinel error
	err      error
}

func (e sentinelError) Error() string { return e.err.Error() }

func (e sentinelError) Unwrap() []error { return []error{e.err, e.sentinel} }

func wrapSentinel(sentinel, err error) error {
	if err == nil {
		return nil
	}
	return sentinelError{sentinel: sentinel, err: err}
}
