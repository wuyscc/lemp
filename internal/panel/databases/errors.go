// Package databases manages the panel's SQLite database and user registry
// alongside live database server operations via the privileged helper.
package databases

import (
	"errors"
	"log"
	"strings"

	"meow/internal/core/errs"
	"meow/internal/panel/helper/rpc"
)

// ErrKind classifies why a database registry operation was refused or failed,
// without HTTP status codes.
type ErrKind int

const (
	ErrNotInstalled    ErrKind = iota + 1 // no database server is installed
	ErrNotFound                           // What names the missing object
	ErrInvalid                            // Fields name the bad input
	ErrExists                             // Fields[0] names the taken name and why
	ErrPendingDeletion                    // an object involved has an unfinished deletion
	ErrDropUnconfirmed                    // the helper did not confirm a drop it may have done
	ErrDropUnverified                     // a resumed deletion cannot prove the drop happened
	ErrAdoptNotSaved                      // ownership was claimed but the registry row was not written
	ErrDeleteNotSaved                     // the drop succeeded but the registry row was not removed
	ErrHelper                             // Cause is the helper's error
	ErrInternal                           // internal error (e.g., SQLite failure) with optional rollback Note
)

// FieldError describes a rejected input field.
type FieldError = errs.FieldError

// Error is the domain error of a database registry operation.
type Error struct {
	Kind   ErrKind
	What   string       // ErrNotFound
	Fields []FieldError // ErrInvalid, ErrExists
	Cause  error        // ErrHelper
	// Note is set when a rolled-back change could not undo every step; it is
	// appended to the public message.
	Note string
}

func (e *Error) Error() string {
	var b strings.Builder
	switch e.Kind {
	case ErrNotInstalled:
		b.WriteString("no database server is installed")
	case ErrNotFound:
		b.WriteString(e.What + " not found")
	case ErrInvalid, ErrExists:
		for i, f := range e.Fields {
			if i > 0 {
				b.WriteString("; ")
			}
			b.WriteString(f.Field + " " + f.Message)
		}
	case ErrPendingDeletion:
		b.WriteString("a database or account involved has a pending deletion")
	case ErrDropUnconfirmed:
		b.WriteString("the database server did not confirm the drop")
	case ErrDropUnverified:
		b.WriteString("the drop cannot be confirmed")
	case ErrAdoptNotSaved:
		b.WriteString("ownership was recorded but the registry entry was not saved")
	case ErrDeleteNotSaved:
		b.WriteString("the drop succeeded but the registry entry was not removed")
	case ErrHelper:
		b.WriteString("helper: " + e.Cause.Error())
	case ErrInternal:
		b.WriteString("internal error.")
	}
	b.WriteString(e.Note)
	return b.String()
}

func (e *Error) Unwrap() error { return e.Cause }

// WithRollbackNote records that a rollback did not finish.
func (e *Error) WithRollbackNote(note string) error {
	cp := *e
	cp.Note += note
	return &cp
}

func notFound(what string) error {
	return &Error{Kind: ErrNotFound, What: what}
}

func invalid(fields ...FieldError) error {
	return &Error{Kind: ErrInvalid, Fields: fields}
}

// exists refuses a name that is already taken; detail says where.
func exists(field, detail string) error {
	return &Error{Kind: ErrExists, Fields: []FieldError{{Field: field, Message: detail}}}
}

func newErr(kind ErrKind) error {
	return &Error{Kind: kind}
}

// helperFailure wraps a failed helper call.
func helperFailure(err error) error {
	return &Error{Kind: ErrHelper, Cause: err}
}

// helperConflict is helperFailure, except that an object already existing on
// the database server is a taken name on field.
func helperConflict(err error, field string) error {
	var he *rpc.Error
	if errors.As(err, &he) && rpc.DBConflictCode(he.Code) {
		log.Printf("helper call failed: %v", err)
		return exists(field, "already exists on the database server")
	}
	return helperFailure(err)
}
