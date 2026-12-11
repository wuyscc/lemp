package isolation

import (
	"errors"
	"testing"
)

func TestCheckCreation(t *testing.T) {
	const key = "abcdefghijklmnopqrstuvwxyz"
	tests := []struct {
		name  string
		entry Entry
		key   string
		ok    bool
	}{
		{"active and same key", Entry{CreationKey: key, State: StateActive}, key, true},
		{"other key", Entry{CreationKey: "other", State: StateActive}, key, false},
		{"provisioning", Entry{CreationKey: key, State: StateProvisioning}, key, false},
		{"entry without key", Entry{State: StateActive}, key, false},
		{"empty key never matches", Entry{State: StateActive}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckCreation(tt.entry, tt.key)
			if tt.ok && err != nil {
				t.Fatalf("err = %v", err)
			}
			if !tt.ok && !errors.Is(err, ErrCreationIdentityMismatch) {
				t.Fatalf("err = %v, want mismatch", err)
			}
		})
	}
}
