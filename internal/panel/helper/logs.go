package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"meow/internal/core/isolation"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

// Log tail limits. A tail reads at most tailWindow bytes from the end of the
// file; a response never exceeds maxTailBytes so it fits the client's read cap.
const (
	maxLineBytes = 4096
	tailWindow   = 4 << 20
	maxTailBytes = 1 << 20
)

// LogsFor lists the fixed (non per-site) logs for an installation.
func LogsFor(e *state.Env) []rpc.LogFile {
	logs := []rpc.LogFile{
		{ID: "nginx-access", Label: "nginx access", Group: "nginx", Path: filepath.Join(LogDir, "access.log")},
		{ID: "nginx-error", Label: "nginx error", Group: "nginx", Path: filepath.Join(LogDir, "error.log")},
	}
	for _, p := range e.PHP {
		path := "/var/log/php" + p.Ver + "-fpm.log"
		if e.Family == "rhel" {
			path = "/var/opt/remi/php" + strings.ReplaceAll(p.Ver, ".", "") + "/log/php-fpm/error.log"
		}
		logs = append(logs, rpc.LogFile{ID: "php-" + p.Ver, Label: "PHP " + p.Ver + " FPM", Group: "php-fpm", Path: path})
	}
	if e.DB.Engine != "" {
		path := "/var/log/mysql/error.log"
		switch {
		case e.Family == "rhel" && e.DB.Engine == "mariadb":
			path = "/var/log/mariadb/mariadb.log"
		case e.Family == "rhel":
			path = "/var/log/mysqld.log"
		}
		logs = append(logs, rpc.LogFile{ID: "db", Label: e.DB.Engine, Group: "database", Path: path})
	}
	return logs
}

// catalogue returns the allowlisted logs that currently exist: the fixed ones
// plus per-site logs found under /meow/<domain>/logs/.
func (s *Server) catalogue() []rpc.LogFile {
	var out []rpc.LogFile
	for _, l := range s.cfg.Logs {
		if fi, err := os.Lstat(l.Path); err == nil && !fi.IsDir() {
			out = append(out, l)
		}
	}
	entries, err := isolation.RegistryAt(s.cfg.Root).List()
	if err != nil {
		return out
	}
	var sites []rpc.LogFile
	for _, e := range entries {
		paths, err := isolation.PathsFor(s.cfg.Root, e.Domain)
		if err != nil {
			continue
		}
		candidates := []struct {
			kind, path string
		}{
			{"access", filepath.Join(paths.NginxLogs, "access.log")},
			{"error", filepath.Join(paths.NginxLogs, "error.log")},
			{"php", filepath.Join(paths.PHPLogs, "error.log")},
		}
		for _, c := range candidates {
			if fi, err := os.Lstat(c.path); err == nil && !fi.IsDir() {
				sites = append(sites, rpc.LogFile{
					ID:    "site:" + e.Domain + ":" + c.kind,
					Label: e.Domain + " " + c.kind,
					Group: "sites",
					Path:  c.path,
				})
			}
		}
	}
	sort.Slice(sites, func(i, j int) bool { return sites[i].ID < sites[j].ID })
	return append(out, sites...)
}

func (s *Server) logList(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	logs := s.catalogue()
	if logs == nil {
		logs = []rpc.LogFile{}
	}
	return rpc.LogListResult{Logs: logs}, nil
}

func (s *Server) logTail(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.LogTailArgs](raw)
	if err != nil {
		return nil, err
	}
	if a.Lines == 0 {
		a.Lines = 200
	}
	if a.Lines < 1 || a.Lines > rpc.MaxTailLines || len(a.Q) > rpc.MaxQueryLen || a.From < 0 || !utf8.ValidString(a.Q) || strings.ContainsAny(a.Q, "\x00\r\n") {
		return nil, errf(rpc.CodeInvalidArgs, "invalid tail arguments")
	}
	var file *rpc.LogFile
	if rpc.LogIDRe.MatchString(a.ID) {
		for _, l := range s.catalogue() {
			if l.ID == a.ID {
				file = &l
				break
			}
		}
	}
	if file == nil {
		return nil, errf(rpc.CodeNotFound, "log not found")
	}
	// os.Root refuses symlinks (and ".." ) that resolve outside the log's directory.
	root, err := os.OpenRoot(filepath.Dir(file.Path))
	if err != nil {
		return nil, logIOErr(err)
	}
	defer root.Close()
	f, err := root.OpenFile(filepath.Base(file.Path), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, logIOErr(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	if !fi.Mode().IsRegular() {
		return nil, errf(rpc.CodePathEscape, "log is not a regular file")
	}
	size := fi.Size()

	start := max(size-tailWindow, 0)
	if a.Follow {
		start = a.From
		if start > size {
			start = 0
		}
		start = max(start, size-tailWindow)
	}
	buf := make([]byte, size-start)
	if _, err := f.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	if a.Follow {
		// Only complete lines; the partial tail is picked up next time.
		i := bytes.LastIndexByte(buf, '\n')
		buf = buf[:i+1]
	} else if start > 0 {
		// Drop the first, probably cut, line.
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
		}
	}
	res := rpc.LogTailResult{Lines: []string{}, Offset: size}
	if a.Follow {
		res.Offset = start + int64(len(buf))
	}
	needle := strings.ToLower(a.Q)
	var lines []string
	for _, ln := range strings.Split(strings.TrimSuffix(string(buf), "\n"), "\n") {
		if ln == "" && len(buf) == 0 {
			continue
		}
		ln = strings.ToValidUTF8(strings.TrimSuffix(ln, "\r"), "�")
		if len(ln) > maxLineBytes {
			ln = strings.ToValidUTF8(ln[:maxLineBytes], "") + "…"
		}
		if needle == "" || strings.Contains(strings.ToLower(ln), needle) {
			lines = append(lines, ln)
		}
	}
	if len(lines) > a.Lines {
		lines = lines[len(lines)-a.Lines:]
	}
	total := 0
	keep := len(lines)
	for keep > 0 && total+len(lines[keep-1])+1 <= maxTailBytes {
		total += len(lines[keep-1]) + 1
		keep--
	}
	if lines != nil {
		res.Lines = lines[keep:]
	}
	return res, nil
}

func logIOErr(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return errf(rpc.CodeNotFound, "log not found")
	case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.ELOOP), strings.Contains(err.Error(), "escapes"):
		return errf(rpc.CodePathEscape, "log path rejected")
	}
	return errf(rpc.CodeIO, fmt.Sprint(err))
}
