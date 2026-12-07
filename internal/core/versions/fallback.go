package versions

import (
	_ "embed"
	"strings"
)

// fallbackData is the built-in offline list (copy of init/versions.fallback):
// product|version|lts|eol|released
//
//go:embed versions.fallback
var fallbackData string

// FallbackRows returns the built-in offline version list for product.
func FallbackRows(product string) []Row { return fallbackRows(product) }

func fallbackRows(product string) []Row {
	var rows []Row
	for _, line := range strings.Split(fallbackData, "\n") {
		f := strings.Split(strings.TrimSpace(line), "|")
		if len(f) < 5 || f[0] != product {
			continue
		}
		rows = append(rows, Row{Version: f[1], LTS: f[2] == "true", EOL: noFalse(f[3]), Released: f[4]})
	}
	return rows
}

func noFalse(s string) string {
	if s == "false" {
		return ""
	}
	return s
}
