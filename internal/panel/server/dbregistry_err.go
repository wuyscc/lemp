package server

import (
	"errors"
	"log"
	"strings"

	"meow/internal/panel/helper/rpc"
)

// dbErrKind classifies why a database registry operation was refused or
// failed, without HTTP. The registry files (dbregistry.go, dbadopt.go,
// dbdelete.go) return these; dbRegistryErr in databases.go turns them into
// the API's statuses, codes and messages.
type dbErrKind int

const (
	dbErrNotInstalled    dbErrKind = iota + 1 // no database server is installed
	dbErrNotFound                             // what names the missing object
	dbErrInvalid                              // fields name the bad input
	dbErrExists                               // fields[0] names the taken name and why
	dbErrPendingDeletion                      // an object involved has an unfinished deletion
	dbErrDropUnconfirmed                      // the helper did not confirm a drop it may have done
	dbErrDropUnverified                       // a resumed deletion cannot prove the drop happened
	dbErrAdoptNotSaved                        // ownership was claimed but the registry row was not written
	dbErrDeleteNotSaved                       // the drop succeeded but the registry row was not removed
	dbErrHelper                               // cause is the helper's error, mapped like any helper failure
)

// dbField is one rejected input field.
type dbField struct {
	Field, Message string
}

// dbRegistryError is the error of a database registry operation.
type dbRegistryError struct {
	kind   dbErrKind
	what   string    // dbErrNotFound
	fields []dbField // dbErrInvalid, dbErrExists
	cause  error     // dbErrHelper
	// note is set when a rolled-back change could not undo every step
	// (see unfinished); it is appended to the public message.
	note string
}

func (e *dbRegistryError) Error() string {
	var b strings.Builder
	switch e.kind {
	case dbErrNotInstalled:
		b.WriteString("no database server is installed")
	case dbErrNotFound:
		b.WriteString(e.what + " not found")
	case dbErrInvalid, dbErrExists:
		for i, f := range e.fields {
			if i > 0 {
				b.WriteString("; ")
			}
			b.WriteString(f.Field + " " + f.Message)
		}
	case dbErrPendingDeletion:
		b.WriteString("a database or account involved has a pending deletion")
	case dbErrDropUnconfirmed:
		b.WriteString("the database server did not confirm the drop")
	case dbErrDropUnverified:
		b.WriteString("the drop cannot be confirmed")
	case dbErrAdoptNotSaved:
		b.WriteString("ownership was recorded but the registry entry was not saved")
	case dbErrDeleteNotSaved:
		b.WriteString("the drop succeeded but the registry entry was not removed")
	case dbErrHelper:
		b.WriteString("helper: " + e.cause.Error())
	}
	b.WriteString(e.note)
	return b.String()
}

func (e *dbRegistryError) Unwrap() error { return e.cause }

// withRollbackNote is how unfinished tells the error that the rollback
// did not finish.
func (e *dbRegistryError) withRollbackNote(note string) error {
	cp := *e
	cp.note += note
	return &cp
}

func dbNotFound(what string) error {
	return &dbRegistryError{kind: dbErrNotFound, what: what}
}

func dbInvalid(fields ...dbField) error {
	return &dbRegistryError{kind: dbErrInvalid, fields: fields}
}

// dbExists refuses a name that is already taken; detail says where.
func dbExists(field, detail string) error {
	return &dbRegistryError{kind: dbErrExists, fields: []dbField{{field, detail}}}
}

func dbErr(kind dbErrKind) error {
	return &dbRegistryError{kind: kind}
}

// dbHelperFailure wraps a failed helper call.
func dbHelperFailure(err error) error {
	return &dbRegistryError{kind: dbErrHelper, cause: err}
}

// dbHelperConflict is dbHelperFailure, except that an object already
// existing on the database server is a taken name on field.
func dbHelperConflict(err error, field string) error {
	var he *rpc.Error
	if errors.As(err, &he) && rpc.DBConflictCode(he.Code) {
		log.Printf("helper call failed: %v", err)
		return dbExists(field, "already exists on the database server")
	}
	return dbHelperFailure(err)
}
