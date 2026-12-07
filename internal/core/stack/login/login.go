// Package login manages nginx basic-auth logins for tools meow puts behind a
// password (/pma, the panel).
package login

import (
	"context"
	"errors"
	"io"

	"meow/internal/core/htpasswd"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/sys"
)

const passChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// Manager creates and records basic-auth logins.
type Manager struct {
	Layout nginx.Layout
	Store  *secrets.Store
	Rand   io.Reader // nil -> crypto/rand.Reader via secrets.RandPass
}

// Create generates a random password for name, writes an apr1 htpasswd entry
// to m.Layout.Htpasswd(name) (replacing any existing entry), records
// <name>_htpasswd_user and <name>_htpasswd_password in m.Store, and returns
// the password.
func (m *Manager) Create(name string) (string, error) {
	return m.CreateWith(name, name, "")
}

// CreateWith writes an apr1 htpasswd entry for username to
// m.Layout.Htpasswd(fileKey) (replacing any existing entry for username),
// records <fileKey>_htpasswd_user and <fileKey>_htpasswd_password in m.Store,
// and returns the password. Empty username defaults to fileKey; empty password
// generates a random 24-character password.
func (m *Manager) CreateWith(fileKey, username, password string) (string, error) {
	if m.Store == nil {
		return "", errors.New("credentials store is not configured")
	}
	if username == "" {
		username = fileKey
	}
	pass := password
	if pass == "" {
		var err error
		pass, err = m.randPass(24)
		if err != nil {
			return "", err
		}
	}
	htPath := m.Layout.Htpasswd(fileKey)
	if err := htpasswd.Set(htPath, username, pass); err != nil {
		return "", err
	}
	// htpasswd.Set writes mode 0640; grant group read to nginx workers when the
	// web user exists on the host (skipped in unprivileged unit tests).
	_ = sys.ChownGroup(context.Background(), nil, htPath, nginx.WebUser)
	if err := m.Store.Set(fileKey+"_htpasswd_user", username); err != nil {
		return "", err
	}
	if err := m.Store.Set(fileKey+"_htpasswd_password", pass); err != nil {
		return "", err
	}
	return pass, nil
}

func (m *Manager) randPass(n int) (string, error) {
	if m.Rand == nil {
		return secrets.RandPass(n)
	}
	out := make([]byte, 0, n)
	buf := make([]byte, 64)
	const limit = 256 - 256%len(passChars)
	for len(out) < n {
		k, err := m.Rand.Read(buf)
		if k > 0 {
			for _, b := range buf[:k] {
				if int(b) < limit && len(out) < n {
					out = append(out, passChars[int(b)%len(passChars)])
				}
			}
		}
		if err != nil {
			if len(out) == n {
				break
			}
			return "", err
		}
	}
	return string(out), nil
}
