package isolation

import "errors"

// ErrCreationIdentityMismatch reports that a registry entry is not the active
// account of the given panel site creation.
var ErrCreationIdentityMismatch = errors.New("site creation identity does not match")

// CheckCreation reports whether e is the active account made for the panel
// site creation key. An empty key never matches.
func CheckCreation(e Entry, key string) error {
	if key == "" || e.CreationKey != key || e.State != StateActive {
		return ErrCreationIdentityMismatch
	}
	return nil
}
