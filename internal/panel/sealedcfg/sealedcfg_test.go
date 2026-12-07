package sealedcfg

import (
	"errors"
	"path/filepath"
	"testing"

	"meow/internal/core/secrets"
)

func TestErrors(t *testing.T) {
	err := NewError(KindNotFound, "not_found", "item not found")
	if err.Error() != "not_found: item not found" {
		t.Fatalf("unexpected Error(): %q", err.Error())
	}
	if !IsKind(err, KindNotFound) {
		t.Fatal("expected IsKind KindNotFound to be true")
	}
	if IsKind(err, KindConflict) {
		t.Fatal("expected IsKind KindConflict to be false")
	}
	if _, ok := ErrKind(errors.New("plain")); ok {
		t.Fatal("expected ErrKind on plain error to be false")
	}

	fe := FieldErr("name", "is required")
	if !IsKind(fe, KindValidation) || len(fe.Fields) != 1 || fe.Fields[0].Field != "name" {
		t.Fatalf("unexpected FieldErr: %+v", fe)
	}

	ve := ValidationErr(FieldError{Field: "a", Message: "m1"}, FieldError{Field: "b", Message: "m2"})
	if !IsKind(ve, KindValidation) || len(ve.Fields) != 2 {
		t.Fatalf("unexpected ValidationErr: %+v", ve)
	}
}

func TestSealedSecretsLifecycle(t *testing.T) {
	type creds struct {
		User string `json:"user"`
		Pass string `json:"pass"`
	}

	// No key configured -> KindUnavailable ("no_key")
	noKey := &secrets.Sealer{}
	if _, err := SealSecrets(noKey, "test-ctx", creds{User: "u", Pass: "p"}, ""); !IsKind(err, KindUnavailable) {
		t.Fatalf("expected KindUnavailable, got %v", err)
	} else {
		var de *Error
		if !errors.As(err, &de) || de.Code != "no_key" {
			t.Fatalf("expected code no_key, got %+v", err)
		}
	}

	sealer := &secrets.Sealer{Path: filepath.Join(t.TempDir(), "key")}
	blob, err := SealSecrets(sealer, "test-ctx", creds{User: "alice", Pass: "s3cr3t"}, "")
	if err != nil {
		t.Fatalf("SealSecrets: %v", err)
	}

	// Empty blob is a no-op
	var empty creds
	if err := OpenSecrets(sealer, "test-ctx", nil, &empty); err != nil {
		t.Fatalf("OpenSecrets(nil): %v", err)
	}
	if empty != (creds{}) {
		t.Fatalf("expected zero value, got %+v", empty)
	}

	// OpenSecrets decrypts
	var got creds
	if err := OpenSecrets(sealer, "test-ctx", blob, &got); err != nil {
		t.Fatalf("OpenSecrets: %v", err)
	}
	if got.User != "alice" || got.Pass != "s3cr3t" {
		t.Fatalf("unexpected creds: %+v", got)
	}

	// MergeSecrets preserves omitted fields
	incoming := creds{User: "bob", Pass: ""}
	if err := MergeSecrets(sealer, "test-ctx", blob, &incoming, func(dst *creds, prev creds) {
		if dst.Pass == "" {
			dst.Pass = prev.Pass
		}
	}); err != nil {
		t.Fatalf("MergeSecrets: %v", err)
	}
	if incoming.User != "bob" || incoming.Pass != "s3cr3t" {
		t.Fatalf("unexpected merged creds: %+v", incoming)
	}
}
