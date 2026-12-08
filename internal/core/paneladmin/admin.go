// Package paneladmin defines the local credential handoff shared by meow and meow-panel.
package paneladmin

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SetupResult describes the first administrator created by the panel.
type SetupResult struct {
	Created  bool   `json:"created"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

func ValidateUsername(username string) error {
	n := utf8.RuneCountInString(username)
	if n < 2 || n > 64 || !utf8.ValidString(username) || strings.TrimSpace(username) != username || strings.ContainsFunc(username, unicode.IsControl) {
		return errors.New("username must have 2–64 characters without surrounding spaces or control characters")
	}
	return nil
}

func ValidatePassword(password string) error {
	n := utf8.RuneCountInString(password)
	if n < 12 || n > 256 || !utf8.ValidString(password) {
		return errors.New("password must have 12–256 characters")
	}
	return nil
}
