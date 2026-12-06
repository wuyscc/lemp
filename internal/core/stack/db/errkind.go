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

// ErrKinds lists every kind KindOf can return.
var ErrKinds = []ErrKind{KindInvalid, KindNotManaged, KindNotOnServer, KindExists, KindOwnedWrite, KindClient, KindOther}

// KindOf classifies a non-nil error from the management methods.
func KindOf(err error) ErrKind {
	var inv *InvalidError
	var ow *OwnedWriteError
	var ce *ClientError
	switch {
	case errors.As(err, &inv):
		return KindInvalid
	case errors.Is(err, ErrNotManaged):
		return KindNotManaged
	case errors.Is(err, ErrNotOnServer):
		return KindNotOnServer
	case errors.Is(err, ErrExists):
		return KindExists
	case errors.As(err, &ow):
		return KindOwnedWrite
	case errors.As(err, &ce):
		return KindClient
	}
	return KindOther
}
