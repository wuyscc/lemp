// Package login manages nginx basic-auth logins for tools meow puts behind a
// password (/pma, the panel).
package login

import (
	"errors"
	"io"

	"meow/internal/core/htpasswd"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/nginx"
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
	if m.Store == nil {
		return "", errors.New("credentials store is not configured")
	}
	pass, err := m.randPass(24)
	if err != nil {
		return "", err
	}
	if err := htpasswd.Set(m.Layout.Htpasswd(name), name, pass); err != nil {
		return "", err
	}
	if err := m.Store.Set(name+"_htpasswd_user", name); err != nil {
		return "", err
	}
	if err := m.Store.Set(name+"_htpasswd_password", pass); err != nil {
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
