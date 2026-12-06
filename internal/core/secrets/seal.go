// Package secrets encrypts small secrets with AES-256-GCM under a random key kept
// in a file outside the database, so a copy of the database alone does not
// reveal them.
//
// # Sealed formats
//
// Version 1 (written by Seal and SealCtx):
//
//	0x01 | nonce (12 bytes) | ciphertext || GCM tag (16 bytes)
//	AAD = 0x01 || ctx
//
// The version byte is authenticated through the AAD as well as being the first
// byte, and ctx binds a value to its purpose (a file name, a column label), so
// a value cannot be moved to another slot that uses a different context.
//
// Legacy (written by the pre-extension Sealer, read only):
//
//	nonce (12 bytes) | ciphertext || GCM tag (16 bytes)
//	AAD = nil
//
// There is no unambiguous marker for the legacy format: a random legacy nonce
// starts with 0x01 about once in 256 values. OpenCtx therefore tries version 1
// when the first byte is 0x01 and the input is long enough, and, only when ctx
// is "", falls back to legacy on any failure. The two never authenticate each
// other's data: version 1 always has a non-empty AAD (starting 0x01) and the
// legacy format always has an empty one, and the nonce positions differ, so a
// wrong guess fails the GCM tag check rather than returning garbage. Callers
// that pass a non-empty ctx never accept legacy data.
package secrets

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"meow/internal/core/sys"
)

const (
	keySize   = 32
	nonceSize = 12 // GCM standard nonce
	tagSize   = 16 // GCM tag
	versionV1 = 0x01

	// maxKeyFile bounds how much of the key file is read; a wrapped key from
	// systemd-creds is a few hundred bytes.
	maxKeyFile = 64 << 10
)

// ErrNoKey is returned when no key file path is configured.
var ErrNoKey = errors.New("encryption key not configured")

var errCorrupt = errors.New("corrupt secret")

// Sealer seals and opens values under the key file at Path ("" = unavailable).
// The key is created on first use with mode 0600; a 0400 file is accepted too,
// and any group or world permission bit is rejected.
//
// The key file is either the 32 raw key bytes, or, if it starts with
// wrappedPrefix ("meow-wrapped\n"), the output of systemd-creds encrypt (see
// creds.go). A wrapped file is always unwrapped with systemd-creds; Wrap only
// decides how a new key file is created.
type Sealer struct {
	Path string
	// Runner runs systemd-creds; nil means sys.Exec{}.
	Runner sys.Runner
	// Wrap creates a new key file wrapped with systemd-creds --with-key=host
	// when systemd-creds is available, and a plain key file otherwise. An
	// existing plain key file is used as is (it is not migrated).
	Wrap bool

	mu  sync.Mutex
	key []byte
}

func (s *Sealer) runner() sys.Runner {
	if s.Runner != nil {
		return s.Runner
	}
	return sys.Exec{}
}

func (s *Sealer) loadKey() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.key != nil {
		return s.key, nil
	}
	if s.Path == "" {
		return nil, ErrNoKey
	}
	content, err := readKeyFile(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		if err := s.createKeyFile(); err != nil {
			return nil, err
		}
		// Read back whatever is on disk now: ours, or the key another
		// process created first.
		content, err = readKeyFile(s.Path)
	}
	if err != nil {
		return nil, err
	}
	key := content
	if isWrapped(content) {
		if key, err = unwrapKey(s.runner(), content[len(wrappedPrefix):]); err != nil {
			return nil, err
		}
	}
	if len(key) != keySize {
		return nil, errors.New("key file must hold a 32-byte key")
	}
	s.key = key
	return key, nil
}

// readKeyFile reads the key file, checking the mode on the opened descriptor.
func readKeyFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("key file must be a regular file with mode 0600 or 0400")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxKeyFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxKeyFile {
		return nil, errors.New("key file too large")
	}
	return b, nil
}

// createKeyFile writes a new random key (wrapped when s.Wrap and systemd-creds
// is available) to a 0600 temp file in the same directory, then hard-links it
// to Path. The link fails if Path exists, so concurrent creators (goroutines
// with separate Sealers, or processes) end up with exactly one key, and a
// reader never sees a partly written file. Losing the race is not an error:
// the caller reads the winner's file. A missing parent directory is created
// with mode 0700 (an existing one is left as it is).
func (s *Sealer) createKeyFile() error {
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	raw := make([]byte, keySize)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	defer clear(raw)
	content := raw
	if s.Wrap && credsAvailable(s.runner()) {
		blob, err := wrapKey(s.runner(), raw)
		if err != nil {
			return err
		}
		content = append([]byte(wrappedPrefix), blob...)
	}

	var suf [8]byte
	if _, err := rand.Read(suf[:]); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(s.Path), "."+filepath.Base(s.Path)+".tmp-"+hex.EncodeToString(suf[:]))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	_, err = f.Write(content)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Link(tmp, s.Path); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("install key file: %w", err)
	}
	return nil
}

func (s *Sealer) gcm() (cipher.AEAD, error) {
	k, err := s.loadKey()
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

func aadV1(ctx string) []byte {
	return append([]byte{versionV1}, ctx...)
}

// Seal is SealCtx with an empty context.
func (s *Sealer) Seal(plain []byte) ([]byte, error) {
	return s.SealCtx("", plain)
}

// Open is OpenCtx with an empty context: it opens version 1 values sealed with
// ctx "" and legacy values.
func (s *Sealer) Open(sealed []byte) ([]byte, error) {
	return s.OpenCtx("", sealed)
}

// SealCtx seals plain in the version 1 format bound to ctx.
func (s *Sealer) SealCtx(ctx string, plain []byte) ([]byte, error) {
	g, err := s.gcm()
	if err != nil {
		return nil, err
	}
	out := make([]byte, 1+nonceSize, 1+nonceSize+len(plain)+tagSize)
	out[0] = versionV1
	if _, err := rand.Read(out[1:]); err != nil {
		return nil, err
	}
	return g.Seal(out, out[1:1+nonceSize], plain, aadV1(ctx)), nil
}

// OpenCtx opens a version 1 value sealed with ctx. With ctx "" it also opens
// legacy values (no version byte, nil AAD); with any other ctx legacy values
// are rejected. Every failure returns the same error and no data.
func (s *Sealer) OpenCtx(ctx string, sealed []byte) ([]byte, error) {
	g, err := s.gcm()
	if err != nil {
		return nil, err
	}
	if len(sealed) >= 1+nonceSize+tagSize && sealed[0] == versionV1 {
		if out, err := g.Open(nil, sealed[1:1+nonceSize], sealed[1+nonceSize:], aadV1(ctx)); err == nil {
			return out, nil
		}
	}
	// Legacy fallback, also for the ~1/256 legacy values whose nonce starts
	// with 0x01 and so failed the attempt above.
	if ctx == "" && len(sealed) >= nonceSize+tagSize {
		if out, err := g.Open(nil, sealed[:nonceSize], sealed[nonceSize:], nil); err == nil {
			return out, nil
		}
	}
	return nil, errCorrupt
}

// OpenCtxOrLegacy opens a version 1 value sealed with ctx, falling back to
// Open (empty context and legacy v0 format) when ctx is non-empty and
// decryption with ctx fails. Use this only when migrating pre-context values.
func (s *Sealer) OpenCtxOrLegacy(ctx string, sealed []byte) ([]byte, error) {
	out, err := s.OpenCtx(ctx, sealed)
	if errors.Is(err, errCorrupt) && ctx != "" {
		return s.Open(sealed)
	}
	return out, err
}

// isWrapped reports whether a key file holds a systemd-creds wrapped key. A
// raw 32-byte random key starts with the 13-byte prefix with probability 2^-104.
func isWrapped(content []byte) bool {
	return bytes.HasPrefix(content, []byte(wrappedPrefix))
}
