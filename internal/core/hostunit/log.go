package hostunit

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DefaultLogLimitLine is appended when a CappedLog reaches MaxBytes.
const DefaultLogLimitLine = "[output limit reached]\n"

// CappedLog manages a size-capped, line-oriented, redacted log file with
// UTF-8 newline-aligned byte-offset reads.
type CappedLog struct {
	Path      string
	MaxBytes  int      // maximum file size in bytes; <= 0 means uncapped
	Secrets   []string // optional literal secrets to mask as "***"
	LimitLine string   // truncation marker line; defaults to DefaultLogLimitLine
}

func (l CappedLog) limitLine() string {
	if l.LimitLine != "" {
		return l.LimitLine
	}
	return DefaultLogLimitLine
}

// OpenWriter creates l.Path exclusively (0600) and returns a LineWriter that
// redacts URL credentials and Secrets, strips non-printable control characters
// other than tabs, and enforces MaxBytes with a truncation marker. Callers
// should Flush the LineWriter before closing the returned io.Closer.
func (l CappedLog) OpenWriter() (*LineWriter, io.Closer, error) {
	f, err := os.OpenFile(l.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, nil, err
	}
	limitLine := l.limitLine()
	written := 0
	capped := false
	writer := &LineWriter{OnLine: func(line string) {
		if capped {
			return
		}
		line = RedactURLAuth(line)
		for _, secret := range l.Secrets {
			if secret != "" {
				line = strings.ReplaceAll(line, secret, "***")
			}
		}
		line = strings.Map(func(r rune) rune {
			if r == '\t' || unicode.IsPrint(r) {
				return r
			}
			return -1
		}, line) + "\n"
		if l.MaxBytes > 0 && written+len(line) > l.MaxBytes-len(limitLine) {
			if l.MaxBytes < len(limitLine) {
				capped = true
				return
			}
			line = limitLine
			capped = true
		}
		n, _ := io.WriteString(f, line)
		written += n
	}}
	return writer, f, nil
}

// Read returns complete lines from l.Path starting at byte offset, bounded by
// maxBytes when maxBytes > 0. Returned offsets stay on UTF-8 and newline
// boundaries (falling back to a UTF-8 rune boundary only when a single line
// exceeds maxBytes). A missing file returns empty output with nil error.
func (l CappedLog) Read(offset int64, maxBytes int) (output string, nextOffset int64, truncated bool, err error) {
	out, err := os.ReadFile(l.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", 0, false, nil
		}
		return "", 0, false, err
	}
	// While a write is in progress, return only complete lines so offsets
	// always fall on a UTF-8 boundary.
	out = out[:bytes.LastIndexByte(out, '\n')+1]
	offset = min(max(offset, 0), int64(len(out)))
	for offset < int64(len(out)) && !utf8.RuneStart(out[offset]) {
		offset++
	}
	end := int64(len(out))
	if maxBytes > 0 && end-offset > int64(maxBytes) {
		window := out[offset : offset+int64(maxBytes)]
		if nl := bytes.LastIndexByte(window, '\n'); nl >= 0 {
			end = offset + int64(nl) + 1
		} else {
			end = offset + int64(maxBytes)
			for end > offset && !utf8.RuneStart(out[end]) {
				end--
			}
		}
	}
	return string(out[offset:end]), end, bytes.HasSuffix(out[:end], []byte(l.limitLine())), nil
}
