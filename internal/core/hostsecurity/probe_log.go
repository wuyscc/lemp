package hostsecurity

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"meow/internal/core/stack/site"
)

func siteProbeDomain(domain string) bool { return site.ValidDomain(domain) }

type probeEvent struct {
	At      time.Time `json:"time"`
	Site    string    `json:"site"`
	Address string    `json:"address"`
	Method  string    `json:"method"`
	Path    string    `json:"path"`
	Status  int       `json:"status"`
	Blocked bool      `json:"blocked"`
}

type probeCursor struct {
	Device uint64
	Inode  uint64
	Offset int64
	Skip   bool
}

func probeSignature(e probeEvent) string {
	if e.Blocked || (e.Method != "GET" && e.Method != "HEAD" && e.Method != "POST") {
		return ""
	}
	switch {
	case e.Status >= 200 && e.Status < 300:
	case e.Status == 403 || e.Status == 404 || e.Status == 444:
	default:
		return ""
	}
	switch {
	case e.Path == "/.env" || strings.HasPrefix(e.Path, "/.env."):
		return "environment-file"
	case e.Path == "/.git/config" || e.Path == "/.git/HEAD":
		return "repository-metadata"
	case e.Path == "/.aws/credentials":
		return "cloud-credentials"
	case e.Path == "/.vscode/sftp.json" || e.Path == "/.config/sftp.json" || e.Path == "/sftp.json":
		return "deployment-config"
	default:
		return ""
	}
}

// Process bounded batches. A partial record stays behind the saved cursor.
func readProbeLog(path string, c probeCursor, observe func(probeEvent)) (probeCursor, error) {
	scan := func(file string, previous bool) (probeCursor, error) {
		f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return c, err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return c, err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.Mode().IsRegular() {
			return c, errors.New("probe log must be a regular file")
		}
		cursor := probeCursor{Device: uint64(stat.Dev), Inode: stat.Ino}
		same := c.Device == cursor.Device && c.Inode == cursor.Inode
		if previous && !same {
			return c, nil
		}
		if same && c.Offset <= info.Size() {
			cursor = c
		}
		if _, err := f.Seek(cursor.Offset, io.SeekStart); err != nil {
			return c, err
		}
		reader := bufio.NewReaderSize(f, 16<<10)
		for consumed := 0; consumed < 4<<20; {
			line, err := reader.ReadSlice('\n')
			switch {
			case errors.Is(err, bufio.ErrBufferFull):
				cursor.Skip = true
			case errors.Is(err, io.EOF):
				return cursor, nil
			case err != nil:
				return cursor, err
			default:
				var event probeEvent
				if !cursor.Skip && json.Unmarshal(bytes.TrimSpace(line), &event) == nil {
					observe(event)
				}
				cursor.Skip = false
			}
			consumed += len(line)
			cursor.Offset += int64(len(line))
		}
		return cursor, nil
	}
	// The most recent renamed log remains uncompressed through one rotation.
	if c.Inode != 0 {
		prior, err := scan(path+".1", true)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return prior, err
		}
		if prior.Offset-c.Offset >= 4<<20 {
			return prior, nil
		}
		c = prior
	}
	next, err := scan(path, false)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	return next, err
}
