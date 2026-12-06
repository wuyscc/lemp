package helper

import (
	"context"
	"errors"
	"testing"

	"meow/internal/core/stack/db"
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

func TestEveryDBErrorKindIsMapped(t *testing.T) {
	for _, k := range db.ErrKinds {
		err := sampleDBErr(t, k)
		if got := db.KindOf(err); got != k {
			t.Errorf("sample for %q classified as %q", k, got)
		}
		rule, ok := dbErrTable[k]
		if !ok || rule.Code == "" {
			t.Errorf("db error kind %q has no row in dbErrTable", k)
			continue
		}
		var he *Error
		if !errors.As(dbErr(context.Background(), err), &he) || he.Code != rule.Code {
			t.Errorf("kind %q: dbErr code != table code %q", k, rule.Code)
		}
	}
	if len(dbErrTable) != len(db.ErrKinds) {
		t.Errorf("dbErrTable has %d rows, db has %d kinds", len(dbErrTable), len(db.ErrKinds))
	}
}
