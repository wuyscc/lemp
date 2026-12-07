// Package totp implements RFC 6238 time-based one-time passwords
// (HMAC-SHA1, 6 digits, 30 second steps).
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	Period     = 30 // seconds
	Digits     = 6
	SecretSize = 20 // bytes (160 bits, the SHA-1 block recommendation)
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewSecret returns a random secret.
func NewSecret() ([]byte, error) {
	s := make([]byte, SecretSize)
	_, err := rand.Read(s)
	return s, err
}

// EncodeSecret is the base32 form authenticator apps expect.
func EncodeSecret(secret []byte) string { return b32.EncodeToString(secret) }

// Step is the time-step counter for t.
func Step(t time.Time) int64 { return t.Unix() / Period }

// Code computes the code for a step counter.
func Code(secret []byte, step int64) string {
	m := hmac.New(sha1.New, secret)
	var c [8]byte
	binary.BigEndian.PutUint64(c[:], uint64(step))
	m.Write(c[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	n := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", Digits, n%1000000)
}

// Verify checks code against the steps now-1..now+1. It returns the matching
// step and true; the caller must reject a step that is not greater than the
// last one it accepted (replay protection). Every candidate is compared in
// constant time.
func Verify(secret []byte, code string, now time.Time) (int64, bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	cur := Step(now)
	var found int64
	ok := 0
	for d := int64(-1); d <= 1; d++ {
		m := subtle.ConstantTimeCompare([]byte(Code(secret, cur+d)), []byte(code))
		// keep the highest matching step
		if m == 1 {
			found, ok = cur+d, 1
		}
	}
	return found, ok == 1
}

// URI is the otpauth:// provisioning URI for authenticator apps.
func URI(issuer, account string, secret []byte) string {
	q := url.Values{"secret": {EncodeSecret(secret)}, "issuer": {issuer}, "algorithm": {"SHA1"},
		"digits": {fmt.Sprint(Digits)}, "period": {fmt.Sprint(Period)}}
	return "otpauth://totp/" + url.PathEscape(issuer) + ":" + url.PathEscape(account) + "?" + q.Encode()
}
