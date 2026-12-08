package sys

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// SingleFile reports whether fi, from Lstat or an open file, is a plain file
// with one name. A second hard link may be another account's file.
func SingleFile(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && fi.Mode().IsRegular() && st.Nlink == 1
}

// ChownFile gives the file at path to owner and group, in a directory that
// someone else can write to: only a SingleFile, and never through a link.
func ChownFile(ctx context.Context, r Runner, path, owner, group string) error {
	if r == nil {
		return errors.New("runner is not configured")
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !SingleFile(fi) {
		return fmt.Errorf("%s is not a plain file with one name", path)
	}
	spec, err := chownSpec(owner, group)
	if err != nil {
		return err
	}
	_, err = r.Run(ctx, Cmd{Name: "chown", Args: []string{"-h", spec, path}})
	return err
}
