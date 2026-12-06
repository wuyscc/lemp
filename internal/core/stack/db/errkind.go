package db

import "errors"

// ErrKind names one class of management error, so callers keep one table
// keyed by kind instead of re-testing each concrete error.
type ErrKind string

const (
	KindInvalid     ErrKind = "invalid"       // *InvalidError
	KindNotManaged  ErrKind = "not_managed"   // ErrNotManaged
	KindNotOnServer ErrKind = "not_on_server" // ErrNotOnServer
	KindExists      ErrKind = "exists"        // ErrExists
	KindOwnedWrite  ErrKind = "owned_write"   // *OwnedWriteError
	KindClient      ErrKind = "client"        // *ClientError
	KindOther       ErrKind = "other"         // anything else
)

// kindRules is the single list of kinds: ErrKinds and KindOf both read it, so
// a kind cannot be listed without a classifier or classified without being
// listed. errkind_test.go fails when a new error type or Err* value in this
// package is missing from it (it would fall back to KindOther).
var kindRules = []struct {
	kind  ErrKind
	match func(error) bool
}{
	{KindInvalid, func(e error) bool { var t *InvalidError; return errors.As(e, &t) }},
	{KindNotManaged, func(e error) bool { return errors.Is(e, ErrNotManaged) }},
	{KindNotOnServer, func(e error) bool { return errors.Is(e, ErrNotOnServer) }},
	{KindExists, func(e error) bool { return errors.Is(e, ErrExists) }},
	{KindOwnedWrite, func(e error) bool { var t *OwnedWriteError; return errors.As(e, &t) }},
	{KindClient, func(e error) bool { var t *ClientError; return errors.As(e, &t) }},
}

// ErrKinds lists every kind KindOf can return, KindOther last.
var ErrKinds = func() []ErrKind {
	var l []ErrKind
	for _, r := range kindRules {
		l = append(l, r.kind)
	}
	return append(l, KindOther)
}()

// KindOf classifies a non-nil error from the management methods.
func KindOf(err error) ErrKind {
	for _, r := range kindRules {
		if r.match(err) {
			return r.kind
		}
	}
	return KindOther
}
