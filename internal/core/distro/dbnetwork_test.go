package distro

import (
	"path/filepath"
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
