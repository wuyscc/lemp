package ui

import "bytes"

// printable drops the control characters but newline and tab, which includes
// the escape that starts a terminal sequence, and bytes that are not UTF-8: a
// lone one can be a control character too.
func printable(b []byte) []byte {
	return bytes.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (r < 0x20 || r >= 0x7f && r <= 0x9f) {
			return -1
		}
		return r
	}, bytes.ToValidUTF8(b, nil))
}
