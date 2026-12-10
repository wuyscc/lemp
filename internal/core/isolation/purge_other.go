//go:build !linux

package isolation

import (
	"errors"
	"io/fs"
	"os"
)

func purgeFolder(root, domain string) error {
	home, err := os.OpenRoot(Home(root))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer home.Close()
	return home.RemoveAll(domain)
}
