package helper

import (
	"context"
	"errors"
	"testing"

	"meow/internal/core/stack/db"
	"meow/internal/panel/helper/rpc"
)

// sampleDBErr builds one error per db kind. A new kind without a sample
// fails here, and one without a table row fails in the next loop.
func sampleDBErr(t *testing.T, k db.ErrKind) error {
	t.Helper()
	switch k {
	case db.KindInvalid:
		_, err := db.ParsePrivileges("nonsense")
		return err
	case db.KindNotManaged:
		return db.ErrNotManaged
	case db.KindNotOnServer:
		return db.ErrNotOnServer
	case db.KindExists:
		return db.ErrExists
	case db.KindOwnedWrite:
		return &db.OwnedWriteError{Err: errors.New("disk")}
	case db.KindClient:
		return &db.ClientError{Num: "1045", State: "28000", Err: errors.New("exit 1")}
	case db.KindOther:
		return errors.New("boom")
	}
	t.Fatalf("no sample error for db kind %q", k)
	return nil
}

// want pins the protocol code and message of every kind to the values the
// helper has always sent (the table must not merely agree with itself).
var wantDBErr = map[db.ErrKind]struct{ code, msg string }{
	db.KindInvalid:     {rpc.CodeInvalidArgs, ""}, // message is the InvalidError's own
	db.KindNotManaged:  {rpc.CodeInvalidArgs, "object not managed by the panel"},
	db.KindNotOnServer: {rpc.CodeInvalidArgs, "not found on the database server"},
	db.KindExists:      {rpc.CodeDBExists, "already exists"},
	db.KindOwnedWrite:  {rpc.CodeIO, "ownership file write failed: disk"},
	db.KindClient:      {rpc.CodeDBFailed, "db client failed: ERROR 1045 (28000)"},
	db.KindOther:       {rpc.CodeDBFailed, "boom"},
}

func TestEveryDBErrorKindIsMapped(t *testing.T) {
	for _, k := range db.ErrKinds {
		err := sampleDBErr(t, k)
		if got := db.KindOf(err); got != k {
			t.Errorf("sample for %q classified as %q", k, got)
		}
		if _, ok := dbErrTable[k]; !ok {
			t.Errorf("db error kind %q has no row in dbErrTable", k)
		}
		w, ok := wantDBErr[k]
		if !ok {
			t.Errorf("no expected protocol code for kind %q", k)
			continue
		}
		var he *rpc.Error
		if !errors.As(dbErr(context.Background(), err), &he) {
			t.Errorf("kind %q: not a helper error", k)
			continue
		}
		wantMsg := w.msg
		if k == db.KindInvalid {
			wantMsg = err.Error()
		}
		if he.Code != w.code || he.Message != wantMsg {
			t.Errorf("kind %q: got %s %q, want %s %q", k, he.Code, he.Message, w.code, wantMsg)
		}
	}
	if len(dbErrTable) != len(db.ErrKinds) {
		t.Errorf("dbErrTable has %d rows, db has %d kinds", len(dbErrTable), len(db.ErrKinds))
	}
}

func TestDBErrTimeoutAndConflictCode(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var he *rpc.Error
	if !errors.As(dbErr(ctx, sampleDBErr(t, db.KindClient)), &he) || he.Code != rpc.CodeTimeout {
		t.Errorf("cancelled ctx: %v", he)
	}
	for _, c := range []string{rpc.CodeDBExists} {
		if !rpc.DBConflictCode(c) {
			t.Errorf("%s should conflict", c)
		}
	}
	for _, c := range []string{rpc.CodeDBFailed, rpc.CodeInvalidArgs, rpc.CodeIO, rpc.CodeTimeout, ""} {
		if rpc.DBConflictCode(c) {
			t.Errorf("%s should not conflict", c)
		}
	}
}
