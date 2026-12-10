// Package isolation gives a site its own user, PHP-FPM pool and folder tree so
// that other sites cannot read it. It must not import core/stack/site, which
// imports it.
package isolation

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// WebUser runs the nginx workers. No PHP pool ever runs as it, so only nginx
// can read site files and connect to site sockets.
const WebUser = "meow-web"

const (
	userPrefix = "s_"
	maxUserLen = 32 // useradd's limit
	hashLen    = 10
)

var (
	nonAlnumRe    = regexp.MustCompile(`[^a-z0-9]`)
	userRe        = regexp.MustCompile(`^[a-z][a-z0-9_-]{2,31}$`)
	creationKeyRe = regexp.MustCompile(`^[A-Z2-7]{26}$`)
)

// ValidCreationKey reports whether key is a panel account creation identifier.
func ValidCreationKey(key string) bool { return creationKeyRe.MatchString(key) }

func slug(domain string) string { return nonAlnumRe.ReplaceAllString(domain, "_") }

// DefaultUser is the first generated account name for the full domain.
func DefaultUser(domain string) string {
	return hashedUser(domain, 0)
}

// HashedUser is the next candidate if the default is occupied.
func HashedUser(domain string) string {
	return hashedUser(domain, 1)
}

func hashedUser(domain string, attempt int) string {
	const keep = maxUserLen - len(userPrefix) - 1 - hashLen
	s := slug(domain)
	sum := sha256.Sum256([]byte(domain + ":" + strconv.Itoa(attempt)))
	return userPrefix + s[:min(len(s), keep)] + "_" + hex.EncodeToString(sum[:])[:hashLen]
}

// ValidUser reports whether name may be chosen for a site. Names of service
// accounts are refused even on a host that does not have them yet, and so are
// the site_ names of ordinary sites, whose removal deletes the account.
func ValidUser(name string) bool {
	return userRe.MatchString(name) &&
		!slices.Contains([]string{"root", "nginx", "mysql", "www-data"}, name) &&
		!strings.HasPrefix(name, "meow") && !strings.HasPrefix(name, "systemd") &&
		!strings.HasPrefix(name, "site_")
}

var siteIDRe = regexp.MustCompile(`^[a-f0-9]{8}$`)

func ValidID(id string) bool { return siteIDRe.MatchString(id) }

// NewID returns a random site id. Socket names use it instead of the domain or
// user, so they stay short and survive a rename.
func NewID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
