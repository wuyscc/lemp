package secrets

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"time"

	"meow/internal/core/sys"
)

// Wrapped key file format:
//
//	"meow-wrapped\n" | output of `systemd-creds encrypt --with-key=host --name=meow-lemp-credentials - -`
//
// The blob after the prefix is stored and fed back byte for byte, so it does
// not matter whether systemd-creds emits base64 text or binary. The raw key is
// only ever passed to systemd-creds over stdin and read back from stdout; it
// never appears in argv or the environment. --with-key=host binds the key file
// to this machine's /var/lib/systemd/credential.secret, so the key file alone
// (in a backup, on another host) does not reveal the key.
const (
	wrappedPrefix = "meow-wrapped\n"
	credName      = "meow-lemp-credentials"
	credsTimeout  = 30 * time.Second
)

func runCreds(r sys.Runner, stdin []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), credsTimeout)
	defer cancel()
	c := sys.Cmd{Name: "systemd-creds", Args: args}
	if stdin != nil {
		c.Stdin = bytes.NewReader(stdin)
	}
	res, err := r.Run(ctx, c)
	if err != nil {
		// Do not include stdout/stderr: stdout may hold key material.
		return nil, err
	}
	return res.Stdout, nil
}

// credsAvailable reports whether `systemd-creds --version` runs and exits 0.
func credsAvailable(r sys.Runner) bool {
	_, err := runCreds(r, nil, "--version")
	return err == nil
}

// wrapKey encrypts raw with the host key and checks that the blob decrypts
// back to raw before it is used, so a key file is never written that cannot be
// read again (which would lose every value sealed under it).
func wrapKey(r sys.Runner, raw []byte) ([]byte, error) {
	blob, err := runCreds(r, raw, "encrypt", "--with-key=host", "--name="+credName, "-", "-")
	if err != nil {
		return nil, fmt.Errorf("systemd-creds encrypt: %w", err)
	}
	if len(blob) == 0 {
		return nil, errors.New("systemd-creds encrypt: empty output")
	}
	back, err := unwrapKey(r, blob)
	if err != nil {
		return nil, err
	}
	defer clear(back)
	if subtle.ConstantTimeCompare(back, raw) != 1 {
		return nil, errors.New("systemd-creds: wrapped key does not decrypt to the original")
	}
	return blob, nil
}

// unwrapKey decrypts a blob produced by wrapKey. There is no fallback: a
// wrapped key file that cannot be decrypted is an error.
func unwrapKey(r sys.Runner, blob []byte) ([]byte, error) {
	raw, err := runCreds(r, blob, "decrypt", "--name="+credName, "-", "-")
	if err != nil {
		return nil, fmt.Errorf("systemd-creds decrypt: %w", err)
	}
	return raw, nil
}
