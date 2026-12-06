// Package render fills @NAME@ placeholders in the nginx/systemd templates.
package render

import (
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"
)

var leftover = regexp.MustCompile(`@[A-Z_]+@`)

// Render replaces every @NAME@ in tpl with vars[NAME], inserting values
// literally. It fails naming the first placeholder left unreplaced.
func Render(tpl string, vars map[string]string) (string, error) {
	pairs := make([]string, 0, len(vars)*2)
	for k, v := range vars {
		pairs = append(pairs, "@"+k+"@", v)
	}
	out := strings.NewReplacer(pairs...).Replace(tpl)
	if m := leftover.FindString(out); m != "" {
		return "", fmt.Errorf("template has an unset variable: %s", m)
	}
	return out, nil
}

// File reads the template at path and renders it. Like the shell original,
// trailing newlines are normalised so the result ends with exactly one "\n".
func File(path string, vars map[string]string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return renderBytes(b, vars)
}

// FS reads the template named name from fsys and renders it. Trailing newlines
// are normalised so the result ends with exactly one "\n", matching File.
func FS(fsys fs.FS, name string, vars map[string]string) (string, error) {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return "", err
	}
	return renderBytes(b, vars)
}

func renderBytes(b []byte, vars map[string]string) (string, error) {
	out, err := Render(strings.TrimRight(string(b), "\n"), vars)
	if err != nil {
		return "", err
	}
	return out + "\n", nil
}
