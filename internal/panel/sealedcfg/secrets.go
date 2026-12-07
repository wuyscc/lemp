package sealedcfg

import (
	"encoding/json"
	"errors"

	"meow/internal/core/secrets"
)

const defaultNoKeyMsg = "storing credentials is not available: no key file is configured"

// OpenSecrets decrypts blob using sealer and ctx and unmarshals the JSON
// payload into out. If blob is empty, it is a no-op and returns nil.
func OpenSecrets(sealer *secrets.Sealer, ctx string, blob []byte, out any) error {
	if len(blob) == 0 {
		return nil
	}
	raw, err := sealer.OpenCtxOrLegacy(ctx, blob)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// SealValue encrypts plaintext with sealer under ctx, mapping secrets.ErrNoKey
// to a KindUnavailable ("no_key") domain error.
func SealValue(sealer *secrets.Sealer, ctx string, plaintext []byte, noKeyMsg string) ([]byte, error) {
	sealed, err := sealer.SealCtx(ctx, plaintext)
	if err != nil {
		if errors.Is(err, secrets.ErrNoKey) {
			if noKeyMsg == "" {
				noKeyMsg = defaultNoKeyMsg
			}
			return nil, NewError(KindUnavailable, "no_key", noKeyMsg)
		}
		return nil, err
	}
	return sealed, nil
}

// SealSecrets marshals in to JSON and seals it with sealer under ctx, mapping
// secrets.ErrNoKey to a KindUnavailable ("no_key") domain error.
func SealSecrets(sealer *secrets.Sealer, ctx string, in any, noKeyMsg string) ([]byte, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	return SealValue(sealer, ctx, raw, noKeyMsg)
}

// MergeSecrets opens existingBlob (if non-empty) into a value of type T and
// calls apply(incoming, prev) so empty fields on incoming can fall back to
// stored values.
func MergeSecrets[T any](sealer *secrets.Sealer, ctx string, existingBlob []byte, incoming *T, apply func(dst *T, prev T)) error {
	if len(existingBlob) == 0 {
		return nil
	}
	var prev T
	if err := OpenSecrets(sealer, ctx, existingBlob, &prev); err != nil {
		return err
	}
	apply(incoming, prev)
	return nil
}
