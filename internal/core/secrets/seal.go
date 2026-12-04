// Package secrets encrypts small secrets with AES-256-GCM under a random key kept
// in a 0600 file outside the database, so a copy of the database alone does
// not reveal them.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"sync"
)

const keySize = 32

// ErrNoKey is returned when no key file path is configured.
var ErrNoKey = errors.New("backup encryption key not configured")

// Sealer seals and opens values under the key file at Path ("" = unavailable).
// The key is created on first use.
type Sealer struct {
	Path string

	mu  sync.Mutex
	key []byte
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
	raw, err := os.ReadFile(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		raw = make([]byte, keySize)
		if _, err := rand.Read(raw); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(s.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		_, err = f.Write(raw)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(s.Path)
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if fi, err := os.Stat(s.Path); err != nil || len(raw) != keySize || fi.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("backup key file must be 32 bytes with mode 0600")
	}
	s.key = raw
	return raw, nil
}

func (s *Sealer) Seal(plain []byte) ([]byte, error) {
	k, err := s.loadKey()
	if err != nil {
		return nil, err
	}
	blk, _ := aes.NewCipher(k)
	g, _ := cipher.NewGCM(blk)
	n := make([]byte, g.NonceSize())
	if _, err := rand.Read(n); err != nil {
		return nil, err
	}
	return g.Seal(n, n, plain, nil), nil
}

func (s *Sealer) Open(sealed []byte) ([]byte, error) {
	k, err := s.loadKey()
	if err != nil {
		return nil, err
	}
	blk, _ := aes.NewCipher(k)
	g, _ := cipher.NewGCM(blk)
	if len(sealed) < g.NonceSize() {
		return nil, errors.New("corrupt secret")
	}
	return g.Open(nil, sealed[:g.NonceSize()], sealed[g.NonceSize():], nil)
}
