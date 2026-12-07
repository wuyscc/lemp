package rpc

import "regexp"

// Log tail limits.
const (
	MaxTailLines = 1000
	MaxQueryLen  = 100
)

// LogFile is one allowlisted log: ID is opaque to clients and resolved by the helper.
type LogFile struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Group string `json:"group"` // nginx | sites | php-fpm | database
	Path  string `json:"-"`
}

// LogIDRe is the shape of every log id (checked by the panel before calling).
var LogIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.:_-]{0,200}$`)

type LogListResult struct {
	Logs []LogFile `json:"logs"`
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
