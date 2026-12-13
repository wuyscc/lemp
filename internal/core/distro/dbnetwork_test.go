package distro

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/stack/db"
)

// The panel's network option file must sit in the directory the tuning file
// uses (one include mechanism) and be a different file, so 'meow tune'
// never rewrites it.
func TestDBNetworkFileSharesTheTuningDir(t *testing.T) {
	ds := map[string]Distro{"debian": newEnv(t, "debian", "bookworm").d, "rhel": newEL(t, "rocky", 9).d}
	for family, d := range ds {
		for _, engine := range []string{"mariadb", "mysql"} {
			tuneConf, netConf := d.DBConfFile(engine), db.NetworkFile(family, engine)
			if filepath.Dir(tuneConf) != filepath.Dir(netConf) || tuneConf == netConf {
				t.Errorf("%s/%s: network %s vs tuning %s", family, engine, netConf, tuneConf)
			}
			if !strings.HasSuffix(netConf, ".cnf") {
				t.Errorf("%s: %s is not read by !includedir", family, netConf)
			}
		}
	}
}

// The helper runs with ProtectSystem=strict: every directory the network
// option file can live in must be writable in its unit, and nothing wider
// than those directories under /etc/mysql.
func TestHelperUnitCanWriteTheDBNetworkFile(t *testing.T) {
	b, err := os.ReadFile("../../../templates/panel/meow-helper.service")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "ReadWritePaths="); ok {
			for _, p := range strings.Fields(v) {
				paths = append(paths, strings.TrimPrefix(p, "-"))
			}
		}
	}
	for _, family := range []string{"debian", "rhel"} {
		for _, engine := range []string{"mariadb", "mysql"} {
			dir := filepath.Dir(db.NetworkFile(family, engine))
			if !slices.Contains(paths, dir) {
				t.Errorf("%s/%s: %s is not in the helper's ReadWritePaths", family, engine, dir)
			}
		}
	}
	if slices.Contains(paths, "/etc/mysql") {
		t.Error("the helper may write all of /etc/mysql; list only the include dirs")
	}
}
