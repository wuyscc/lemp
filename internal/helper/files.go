package helper

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"meow/internal/core/fsx"
)

// ValidFilePath: "" (the site root) or a relative path of at most
// MaxPathDepth non-empty segments, none "." or "..", each at most MaxNameLen
// bytes of valid UTF-8 without control characters (NUL included) or '\'.
// No leading or trailing '/'. Symlink escapes are stopped later by os.Root.
func ValidFilePath(p string) bool {
	if p == "" {
		return true
	}
	if len(p) > MaxPathLen || !utf8.ValidString(p) {
		return false
	}
	segs := strings.Split(p, "/")
	if len(segs) > MaxPathDepth {
		return false
	}
	for _, s := range segs {
		if s == "" || s == "." || s == ".." || len(s) > MaxNameLen ||
			strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || r == '\\' }) >= 0 {
			return false
		}
	}
	return true
}

func checkRel(p string, needNonEmpty bool) error {
	if !ValidFilePath(p) || (needNonEmpty && p == "") {
		return errf(CodeInvalidArgs, "invalid path")
	}
	return nil
}

// newEntryOwner is the ownership rule for files and directories the helper
// creates in the site tree. The installer layout keeps code root-owned and
// group-readable by the web group (files 0640, dirs 0750), and makes only the
// directories PHP must write to (the site root, uploads, caches, ...) owned
// by the web user. So: under a parent owned by the web user (a writable dir)
// the new entry inherits that parent's owner and group, so PHP can keep
// managing what it can already write; anywhere else it is root:<web group>.
func (s *Server) newEntryOwner(parentUID, parentGID int) (uid, gid int) {
	if parentUID == s.cfg.WebUID {
		return parentUID, parentGID
	}
	return 0, s.cfg.WebGID
}

const (
	newFileMode = fs.FileMode(0o640)
	newDirMode  = fs.FileMode(0o750)
)

// mapFSErr turns os errors into structured ones. Messages are fixed strings:
// the panel logs but never shows them.
func mapFSErr(err error) error {
	var he *Error
	if errors.As(err, &he) {
		return err
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return errf(CodeNotFound, "not found")
	case errors.Is(err, syscall.ENOTEMPTY): // before ErrExist: ENOTEMPTY matches it too
		return errf(CodeNotEmpty, "directory is not empty")
	case errors.Is(err, fs.ErrExist):
		return errf(CodeExists, "already exists")
	case errors.Is(err, syscall.ENOTDIR):
		return errf(CodeInvalidArgs, "a path component is not a directory")
	case errors.Is(err, syscall.EISDIR):
		return errf(CodeInvalidArgs, "is a directory")
	case errors.Is(err, syscall.ELOOP), strings.Contains(err.Error(), "escapes from parent"):
		return errf(CodePathEscape, "path escapes the site directory")
	}
	return errf(CodeIO, err.Error())
}

// openSite opens <sites_root>/<domain> as a jail.
func (s *Server) openSite(domain string) (*os.Root, error) {
	if !ValidDomain(domain) {
		return nil, errf(CodeInvalidArgs, "invalid domain")
	}
	if s.cfg.SitesRoot == "" {
		return nil, errf(CodeInvalidArgs, "file manager not configured")
	}
	r, err := os.OpenRoot(s.cfg.SitesRoot)
	if err != nil {
		return nil, errf(CodeIO, err.Error())
	}
	defer r.Close()
	site, err := r.OpenRoot(domain)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errf(CodeNotFound, "site directory not found")
		}
		return nil, errf(CodePathEscape, "site directory is not usable")
	}
	return site, nil
}

// openParent opens the directory that holds rel (non-empty) and returns it
// with rel's last segment.
func openParent(site *os.Root, rel string) (*os.Root, string, error) {
	dir, err := site.OpenRoot(path.Dir(rel))
	if err != nil {
		return nil, "", mapFSErr(err)
	}
	return dir, path.Base(rel), nil
}

func dot(rel string) string {
	if rel == "" {
		return "."
	}
	return rel
}

func entryType(m fs.FileMode) string {
	switch {
	case m.IsDir():
		return "dir"
	case m.IsRegular():
		return "file"
	case m&fs.ModeSymlink != 0:
		return "symlink"
	}
	return "other"
}

func modeStr(m fs.FileMode) string { return "0" + strconv.FormatUint(uint64(m.Perm()), 8) }

func (s *Server) fsList(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[FileArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := checkRel(a.Path, false); err != nil {
		return nil, err
	}
	site, err := s.openSite(a.Domain)
	if err != nil {
		return nil, err
	}
	defer site.Close()
	d, err := site.Open(dot(a.Path))
	if err != nil {
		return nil, mapFSErr(err)
	}
	defer d.Close()
	if fi, err := d.Stat(); err != nil {
		return nil, mapFSErr(err)
	} else if !fi.IsDir() {
		return nil, errf(CodeInvalidArgs, "not a directory")
	}
	des, err := d.ReadDir(-1)
	if err != nil {
		return nil, mapFSErr(err)
	}
	res := FSListResult{Entries: []FSEntry{}}
	for _, de := range des {
		fi, err := de.Info()
		if err != nil {
			continue // vanished while listing
		}
		res.Entries = append(res.Entries, FSEntry{Name: de.Name(), Type: entryType(fi.Mode()), Size: fi.Size(),
			Mode: modeStr(fi.Mode()), MTime: fi.ModTime().Unix()})
	}
	slices.SortFunc(res.Entries, func(x, y FSEntry) int {
		if (x.Type == "dir") != (y.Type == "dir") {
			if x.Type == "dir" {
				return -1
			}
			return 1
		}
		if c := strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name)); c != 0 {
			return c
		}
		return strings.Compare(x.Name, y.Name)
	})
	if len(res.Entries) > MaxListEntries {
		res.Entries, res.Truncated = res.Entries[:MaxListEntries], true
	}
	return res, nil
}

func (s *Server) fsRead(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[FileArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := checkRel(a.Path, true); err != nil {
		return nil, err
	}
	site, err := s.openSite(a.Domain)
	if err != nil {
		return nil, err
	}
	defer site.Close()
	// O_NONBLOCK: opening a FIFO planted in the site must not hang the helper.
	f, err := site.OpenFile(a.Path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, mapFSErr(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, mapFSErr(err)
	}
	if !fi.Mode().IsRegular() {
		return nil, errf(CodeInvalidArgs, "not a regular file")
	}
	if fi.Size() > MaxEditBytes {
		return nil, errf(CodeTooLarge, "file too large to edit")
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxEditBytes+1))
	if err != nil {
		return nil, mapFSErr(err)
	}
	if len(b) > MaxEditBytes {
		return nil, errf(CodeTooLarge, "file too large to edit")
	}
	if bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
		return nil, errf(CodeBinary, "not a text file")
	}
	return FSReadResult{Content: string(b), Size: int64(len(b)), Mode: modeStr(fi.Mode()), MTime: fi.ModTime().Unix()}, nil
}

// putFile creates or atomically replaces the regular file rel in the site.
// An existing file keeps owner, group and mode; a new one follows
// newEntryOwner with mode 0640.
func (s *Server) putFile(domain, rel string, data []byte, overwrite bool) error {
	site, err := s.openSite(domain)
	if err != nil {
		return err
	}
	defer site.Close()
	dir, base, err := openParent(site, rel)
	if err != nil {
		return err
	}
	defer dir.Close()
	var uid, gid int
	perm := newFileMode
	fi, err := dir.Lstat(base)
	switch {
	case err == nil:
		if !fi.Mode().IsRegular() {
			return errf(CodeInvalidArgs, "target exists and is not a regular file")
		}
		if !overwrite {
			return errf(CodeExists, "already exists")
		}
		st := fi.Sys().(*syscall.Stat_t)
		uid, gid, perm = int(st.Uid), int(st.Gid), fi.Mode().Perm()
	case errors.Is(err, fs.ErrNotExist):
		pi, err := dir.Stat(".")
		if err != nil {
			return mapFSErr(err)
		}
		pst := pi.Sys().(*syscall.Stat_t)
		uid, gid = s.newEntryOwner(int(pst.Uid), int(pst.Gid))
	default:
		return mapFSErr(err)
	}
	if err := fsx.WriteFileRoot(dir, base, data, perm, uid, gid); err != nil {
		return mapFSErr(err)
	}
	return nil
}

func (s *Server) fsWrite(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[FSWriteArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := checkRel(a.Path, true); err != nil {
		return nil, err
	}
	if len(a.Content) > MaxEditBytes {
		return nil, errf(CodeTooLarge, "content too large")
	}
	return struct{}{}, s.putFile(a.Domain, a.Path, []byte(a.Content), true)
}

func (s *Server) fsUpload(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[FSUploadArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := checkRel(a.Path, true); err != nil {
		return nil, err
	}
	if base64.StdEncoding.DecodedLen(len(a.Data)) > MaxUploadBytes+2 {
		return nil, errf(CodeTooLarge, "upload too large")
	}
	data, err := base64.StdEncoding.DecodeString(a.Data)
	if err != nil {
		return nil, errf(CodeInvalidArgs, "data is not valid base64")
	}
	if len(data) > MaxUploadBytes {
		return nil, errf(CodeTooLarge, "upload too large")
	}
	return struct{}{}, s.putFile(a.Domain, a.Path, data, a.Overwrite)
}

func (s *Server) fsMkdir(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[FileArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := checkRel(a.Path, true); err != nil {
		return nil, err
	}
	site, err := s.openSite(a.Domain)
	if err != nil {
		return nil, err
	}
	defer site.Close()
	dir, base, err := openParent(site, a.Path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	pi, err := dir.Stat(".")
	if err != nil {
		return nil, mapFSErr(err)
	}
	pst := pi.Sys().(*syscall.Stat_t)
	uid, gid := s.newEntryOwner(int(pst.Uid), int(pst.Gid))
	if err := dir.Mkdir(base, newDirMode); err != nil {
		return nil, mapFSErr(err)
	}
	// Chown/chmod through an fd opened without following symlinks: the tree
	// is writable by PHP, which could swap the new dir for a symlink.
	d, err := dir.OpenFile(base, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err == nil {
		defer d.Close()
		if err = d.Chown(uid, gid); err == nil {
			err = d.Chmod(newDirMode) // undo umask
		}
	}
	if err != nil {
		dir.Remove(base)
		return nil, mapFSErr(err)
	}
	return struct{}{}, nil
}

func (s *Server) fsDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[FSDeleteArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := checkRel(a.Path, true); err != nil { // "" would be the site root
		return nil, err
	}
	site, err := s.openSite(a.Domain)
	if err != nil {
		return nil, err
	}
	defer site.Close()
	dir, base, err := openParent(site, a.Path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	fi, err := dir.Lstat(base)
	if err != nil {
		return nil, mapFSErr(err)
	}
	if fi.IsDir() && a.Recursive {
		err = dir.RemoveAll(base)
	} else {
		err = dir.Remove(base) // symlinks are removed, never followed
	}
	if err != nil {
		return nil, mapFSErr(err)
	}
	return struct{}{}, nil
}

func (s *Server) fsRename(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[FSRenameArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(checkRel(a.From, true), checkRel(a.To, true)); err != nil {
		return nil, errf(CodeInvalidArgs, "invalid path")
	}
	if a.From == a.To || strings.HasPrefix(a.To, a.From+"/") {
		return nil, errf(CodeInvalidArgs, "cannot move a path into itself")
	}
	site, err := s.openSite(a.Domain)
	if err != nil {
		return nil, err
	}
	defer site.Close()
	if _, err := site.Lstat(a.From); err != nil {
		return nil, mapFSErr(err)
	}
	// Root.Rename would silently replace an existing file.
	if _, err := site.Lstat(a.To); err == nil {
		return nil, errf(CodeExists, "target already exists")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, mapFSErr(err)
	}
	if err := site.Rename(a.From, a.To); err != nil {
		return nil, mapFSErr(err)
	}
	return struct{}{}, nil
}
