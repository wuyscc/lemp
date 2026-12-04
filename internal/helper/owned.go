package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// OwnedFile is where the helper records the databases and accounts it
// created. Fixed by the helper (ConfigFor), never taken from env or requests.
const OwnedFile = "/var/lib/lemp/db-owned.json"

// owned lists what the helper created. Users are "name@host".
type owned struct {
	DBs   []string `json:"dbs"`
	Users []string `json:"users"`
}

func ownedUser(user, host string) string { return user + "@" + host }

func (o *owned) add(list *[]string, v string) {
	if !slices.Contains(*list, v) {
		*list = append(*list, v)
	}
}

func (o *owned) remove(list *[]string, v string) {
	*list = slices.DeleteFunc(*list, func(x string) bool { return x == v })
}

// loadOwned reads the ownership file. A missing file is empty; anything that
// is not a regular file owned by the helper's euid with no group/other
// access, or does not parse strictly, is an error (the helper refuses to start).
func loadOwned(path string) (owned, error) {
	o := owned{DBs: []string{}, Users: []string{}}
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return o, nil
	}
	if err != nil {
		return o, err
	}
	st, _ := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || st == nil || int(st.Uid) != os.Geteuid() || fi.Mode().Perm()&0o077 != 0 {
		return o, fmt.Errorf("helper: %s must be a regular file owned by uid %d with mode 0600", path, os.Geteuid())
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return o, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil || dec.More() || o.DBs == nil || o.Users == nil {
		return o, fmt.Errorf("helper: %s is corrupt", path)
	}
	return o, nil
}

// saveOwned writes o atomically (temp file 0600 + fsync + rename).
func saveOwned(path string, o owned) error {
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// owns refuses (before any exec) a database or account the helper did not
// create. Empty db or user skips that part.
func (s *Server) owns(db, user, host string) error {
	if (db != "" && !slices.Contains(s.owned.DBs, db)) ||
		(user != "" && !slices.Contains(s.owned.Users, ownedUser(user, host))) {
		return errf(CodeInvalidArgs, "object not managed by the panel")
	}
	return nil
}

// own applies change to a copy of the ownership list and saves it; runs
// under the action mutex after the SQL succeeded. If saving fails, undoSQL
// (if any) removes the object just created so nothing unowned is left.
func (s *Server) own(ctx context.Context, change func(*owned), undoSQL string) error {
	next := owned{DBs: slices.Clone(s.owned.DBs), Users: slices.Clone(s.owned.Users)}
	change(&next)
	if err := saveOwned(s.cfg.OwnedFile, next); err != nil {
		if undoSQL != "" {
			if uerr := s.execSQL(ctx, undoSQL, "", ""); uerr != nil {
				log.Printf("helper: undo after ownership write failure failed: %v", uerr)
			}
		}
		return errf(CodeIO, "ownership file write failed: "+err.Error())
	}
	s.owned = next
	return nil
}
