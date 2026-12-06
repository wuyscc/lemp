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
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"meow/internal/core/state"
)

// Log tail limits. A tail reads at most tailWindow bytes from the end of the
// file; a response never exceeds maxTailBytes so it fits the client's read cap.
const (
	MaxTailLines = 1000
	MaxQueryLen  = 100
	maxLineBytes = 4096
	tailWindow   = 4 << 20
	maxTailBytes = 1 << 20
)

// LogFile is one allowlisted log: ID is opaque to clients and resolved here.
type LogFile struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Group string `json:"group"` // nginx | sites | php-fpm | database
	Path  string `json:"-"`
}

// siteLogRe matches the per-site log names the vhost template writes.
var siteLogRe = regexp.MustCompile(`^(.+)\.(access|error)\.log$`)

// LogIDRe is the shape of every log id (checked by the panel before calling).
var LogIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.:_-]{0,200}$`)

// LogsFor lists the fixed (non per-site) logs for an installation.
func LogsFor(e *state.Env) []LogFile {
	logs := []LogFile{
		{"nginx-access", "nginx access", "nginx", filepath.Join(LogDir, "access.log")},
		{"nginx-error", "nginx error", "nginx", filepath.Join(LogDir, "error.log")},
	}
	for _, p := range e.PHP {
		path := "/var/log/php" + p.Ver + "-fpm.log"
		if e.Family == "rhel" {
			path = "/var/opt/remi/php" + strings.ReplaceAll(p.Ver, ".", "") + "/log/php-fpm/error.log"
		}
		logs = append(logs, LogFile{"php-" + p.Ver, "PHP " + p.Ver + " FPM", "php-fpm", path})
	}
	if e.DB.Engine != "" {
		path := "/var/log/mysql/error.log"
		switch {
		case e.Family == "rhel" && e.DB.Engine == "mariadb":
			path = "/var/log/mariadb/mariadb.log"
		case e.Family == "rhel":
			path = "/var/log/mysqld.log"
		}
		logs = append(logs, LogFile{"db", e.DB.Engine, "database", path})
	}
	return logs
}

// catalogue returns the allowlisted logs that currently exist: the fixed ones
// plus per-site logs found in LogDir (names must match a valid domain).
func (s *Server) catalogue() []LogFile {
	var out []LogFile
	for _, l := range s.cfg.Logs {
		if fi, err := os.Lstat(l.Path); err == nil && !fi.IsDir() {
			out = append(out, l)
		}
	}
	if s.cfg.LogDir == "" {
		return out
	}
	ents, _ := os.ReadDir(s.cfg.LogDir)
	var sites []LogFile
	for _, e := range ents {
		m := siteLogRe.FindStringSubmatch(e.Name())
		if m == nil || !ValidDomain(m[1]) || e.IsDir() {
			continue
		}
		sites = append(sites, LogFile{"site:" + m[1] + ":" + m[2], m[1] + " " + m[2], "sites", filepath.Join(s.cfg.LogDir, e.Name())})
	}
	sort.Slice(sites, func(i, j int) bool { return sites[i].ID < sites[j].ID })
	return append(out, sites...)
}

type LogListResult struct {
	Logs []LogFile `json:"logs"`
}

func (s *Server) logList(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	logs := s.catalogue()
	if logs == nil {
		logs = []LogFile{}
	}
	return LogListResult{Logs: logs}, nil
}

// LogTailArgs: with Follow false, the last Lines lines (matching Q, a
// case-insensitive substring, if set). With Follow true, whole lines appended
// after byte offset From (restarting at 0 if the file was truncated or rotated).
type LogTailArgs struct {
	ID     string `json:"id"`
	Lines  int    `json:"lines,omitempty"`
	Q      string `json:"q,omitempty"`
	Follow bool   `json:"follow,omitempty"`
	From   int64  `json:"from,omitempty"`
}

// LogTailResult.Offset is the byte offset just after the last line returned
// (pass it as From to follow).
type LogTailResult struct {
	Lines  []string `json:"lines"`
	Offset int64    `json:"offset"`
}

func (s *Server) logTail(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[LogTailArgs](raw)
	if err != nil {
		return nil, err
	}
	if a.Lines == 0 {
		a.Lines = 200
	}
	if a.Lines < 1 || a.Lines > MaxTailLines || len(a.Q) > MaxQueryLen || a.From < 0 || !utf8.ValidString(a.Q) || strings.ContainsAny(a.Q, "\x00\r\n") {
		return nil, errf(CodeInvalidArgs, "invalid tail arguments")
	}
	var file *LogFile
	if LogIDRe.MatchString(a.ID) {
		for _, l := range s.catalogue() {
			if l.ID == a.ID {
				file = &l
				break
			}
		}
	}
	if file == nil {
		return nil, errf(CodeNotFound, "log not found")
	}
	// os.Root refuses symlinks (and ".." ) that resolve outside the log's directory.
	root, err := os.OpenRoot(filepath.Dir(file.Path))
	if err != nil {
		return nil, logIOErr(err)
	}
	defer root.Close()
	f, err := root.Open(filepath.Base(file.Path))
	if err != nil {
		return nil, logIOErr(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, errf(CodeIO, err.Error())
	}
	if !fi.Mode().IsRegular() {
		return nil, errf(CodePathEscape, "log is not a regular file")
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
		return nil, errf(CodeIO, err.Error())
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
	res := LogTailResult{Lines: []string{}, Offset: size}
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
		return errf(CodeNotFound, "log not found")
	case errors.Is(err, fs.ErrPermission), strings.Contains(err.Error(), "escapes"):
		return errf(CodePathEscape, "log path rejected")
	}
	return errf(CodeIO, fmt.Sprint(err))
}
