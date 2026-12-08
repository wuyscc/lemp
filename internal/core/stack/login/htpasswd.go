// Package htpasswd manages nginx basic-auth files without apache2-utils.
package login

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// rename is a seam so tests can fail Set after the temp file exists.
var rename = os.Rename

var userRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ValidateUsername checks whether user can be written to an htpasswd file.
func ValidateUsername(user string) error {
	if !userRe.MatchString(user) {
		return fmt.Errorf("bad htpasswd user name: %q", user)
	}
	return nil
}

// Set adds user or replaces its password (apr1/MD5) in the htpasswd file at
// path. The write is atomic (temp file in the same directory, then rename),
// the file mode is 0640 and the parent directory is created with 0755. Set
// does not chown: when running as root the caller must set the owner
// (root:nginx) itself.
func Set(path, user, pass string) (err error) {
	if err := ValidateUsername(user); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var lines []string
	switch b, rerr := os.ReadFile(path); {
	case rerr == nil:
		for _, l := range strings.Split(string(b), "\n") {
			if l == "" {
				continue
			}
			if u, _, _ := strings.Cut(l, ":"); u != user {
				lines = append(lines, l)
			}
		}
	case !os.IsNotExist(rerr):
		return rerr
	}
	salt, err := newSalt()
	if err != nil {
		return err
	}
	lines = append(lines, user+":"+Apr1(pass, salt))

	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if err = tmp.Chmod(0o640); err != nil {
		return err
	}
	if _, err = tmp.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return rename(tmp.Name(), path)
}

func newSalt() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = itoa64[int(b[i])%64]
	}
	return string(b), nil
}
