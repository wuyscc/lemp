package hostunit

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCappedLogMissingFile(t *testing.T) {
	log := CappedLog{Path: filepath.Join(t.TempDir(), "missing.log")}
	out, next, trunc, err := log.Read(0, 0)
	if err != nil || out != "" || next != 0 || trunc {
		t.Fatalf("missing Read = (%q, %d, %t, %v), want empty", out, next, trunc, err)
	}
}

func TestCappedLogWriteRedactAndIncrementalRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "job.log")
	log := CappedLog{
		Path:     path,
		MaxBytes: 4096,
		Secrets:  []string{"super-secret-token", ""},
	}
	w, closer, err := log.OpenWriter()
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(w, "fetch https://alice:pw@example.org/pkg\twith token super-secret-token\x07!")
	fmt.Fprint(w, "partial-without-newline")

	// Partial line must not be returned yet.
	out, next, trunc, err := log.Read(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantFirst := "fetch https://***@example.org/pkg\twith token ***!\n"
	if out != wantFirst || next != int64(len(wantFirst)) || trunc {
		t.Fatalf("live Read = (%q, %d, %t), want (%q, %d, false)", out, next, trunc, wantFirst, len(wantFirst))
	}

	w.Flush()
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}

	out, next2, trunc, err := log.Read(next, 0)
	if err != nil {
		t.Fatal(err)
	}
	if out != "partial-without-newline\n" || next2 <= next || trunc {
		t.Fatalf("final Read = (%q, %d, %t)", out, next2, trunc)
	}

	// Negative or past-end offset clamping.
	out, nextEnd, _, err := log.Read(99999, 0)
	if err != nil || out != "" || nextEnd != next2 {
		t.Fatalf("past-end Read = (%q, %d, %v), want empty at %d", out, nextEnd, err, next2)
	}
}

func TestCappedLogMaxBytesTruncation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "capped.log")
	const capBytes = 128
	log := CappedLog{Path: path, MaxBytes: capBytes}
	w, closer, err := log.OpenWriter()
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		fmt.Fprintln(w, strings.Repeat("x", 32))
	}
	w.Flush()
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > capBytes {
		t.Fatalf("file size %d exceeds cap %d", len(raw), capBytes)
	}
	out, next, trunc, err := log.Read(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !trunc || !strings.HasSuffix(out, DefaultLogLimitLine) || next != int64(len(raw)) {
		t.Fatalf("capped Read = (len=%d, next=%d, trunc=%t), want trunc=true suffix %q", len(out), next, trunc, DefaultLogLimitLine)
	}
}

func TestCappedLogReadUTF8AndNewlineBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "utf8.log")
	log := CappedLog{Path: path}
	w, closer, err := log.OpenWriter()
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(w, "αβγδε") // 10 bytes + \n = 11 bytes
	fmt.Fprintln(w, "ζηθικ") // 10 bytes + \n = 11 bytes
	w.Flush()
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}

	// maxBytes=15 fits the first line (11 bytes) but not the second, so it aligns to '\n'.
	out1, off1, trunc, err := log.Read(0, 15)
	if err != nil || trunc {
		t.Fatalf("Read chunk 1 err=%v trunc=%t", err, trunc)
	}
	if out1 != "αβγδε\n" || off1 != 11 {
		t.Fatalf("chunk 1 = (%q, %d), want (%q, 11)", out1, off1, "αβγδε\n")
	}

	out2, off2, trunc, err := log.Read(off1, 15)
	if err != nil || trunc {
		t.Fatalf("Read chunk 2 err=%v trunc=%t", err, trunc)
	}
	if out2 != "ζηθικ\n" || off2 != 22 {
		t.Fatalf("chunk 2 = (%q, %d), want (%q, 22)", out2, off2, "ζηθικ\n")
	}

	// Single line exceeding maxBytes must still split on a valid UTF-8 rune boundary.
	outSmall, offSmall, _, err := log.Read(0, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(outSmall) || len(outSmall) == 0 || len(outSmall) > 5 {
		t.Fatalf("small Read = (%q, %d), want valid non-empty UTF-8 <= 5 bytes", outSmall, offSmall)
	}
}
