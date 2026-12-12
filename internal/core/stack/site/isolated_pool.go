package site

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	PoolMinChildren = 1
	PoolMaxChildren = 200

	panelPoolOverride = "; meow-panel ini: "
)

// PoolIniLimit bounds a PHP override and supplies its PHP-FPM value suffix.
type PoolIniLimit struct {
	Min  int    `json:"min"`
	Max  int    `json:"max"`
	Unit string `json:"unit,omitempty"`
}

// PoolIniLimits lists the PHP overrides accepted by the panel.
var PoolIniLimits = map[string]PoolIniLimit{
	"memory_limit":        {32, 4096, "M"},
	"upload_max_filesize": {1, 2048, "M"},
	"post_max_size":       {1, 2048, "M"},
	"max_execution_time":  {1, 3600, ""},
	"max_input_vars":      {100, 100000, ""},
}

// PoolTuning records the process settings and explicit INI overrides for a
// panel-managed pool. Site ini settings are loaded separately on each render.
type PoolTuning struct {
	PM          string
	MaxChildren int
	Ini         []PoolIni
}

// PoolIniPairs turns explicit panel overrides (values in PoolIniLimits
// units) into pool ini settings, in stable key order.
func PoolIniPairs(m map[string]int) []PoolIni {
	out := make([]PoolIni, 0, len(m))
	for k, v := range m {
		out = append(out, PoolIni{Key: k, Value: strconv.Itoa(v) + PoolIniLimits[k].Unit})
	}
	slices.SortFunc(out, func(a, b PoolIni) int { return strings.Compare(a.Key, b.Key) })
	return out
}

func validPoolOverride(entry PoolIni) bool {
	limit, ok := PoolIniLimits[entry.Key]
	if !ok {
		return false
	}
	value, hasUnit := strings.CutSuffix(entry.Value, limit.Unit)
	n, err := strconv.Atoi(value)
	return hasUnit && err == nil && n >= limit.Min && n <= limit.Max && value == strconv.Itoa(n)
}

// readPoolTuning recovers panel choices from the installed pool. Older panel
// pools flattened INI values into directives without recording their source.
// For those pools, retain applied values that the panel could have supplied.
func readPoolTuning(pool, domain string, legacyPanel bool) (*PoolTuning, error) {
	r, err := os.OpenRoot(filepath.Dir(pool))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	name := filepath.Base(pool)
	fi, err := r.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: PHP pool is not a regular file", pool)
	}
	data, err := r.ReadFile(name)
	if err != nil {
		return nil, err
	}
	header, rest, _ := strings.Cut(string(data), "\n")
	legacy := header == defaultPoolHeader && legacyPanel
	if header != panelPoolHeader && !legacy {
		return nil, nil
	}
	tuning := &PoolTuning{}
	inPool := false
	for line := range strings.SplitSeq(rest, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			inPool = line == "[meow-"+domain+"]"
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if override, ok := strings.CutPrefix(key, panelPoolOverride); ok && !legacy {
			tuning.Ini = append(tuning.Ini, PoolIni{Key: override, Value: value})
			continue
		}
		if !inPool {
			continue
		}
		switch key {
		case "pm":
			tuning.PM = value
		case "pm.max_children":
			tuning.MaxChildren, _ = strconv.Atoi(value)
		default:
			if directive, ok := strings.CutPrefix(key, "php_admin_value["); ok && legacy {
				if override, ok := strings.CutSuffix(directive, "]"); ok {
					tuning.Ini = append(tuning.Ini, PoolIni{Key: override, Value: value})
				}
			}
		}
	}
	return tuning, nil
}
