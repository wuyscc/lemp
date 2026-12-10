package helper

import (
	"encoding/json"
	"testing"

	"meow/internal/core/packages"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

func TestPHPExtensionPackageCatalogUsesInstalledVersionAndRecipe(t *testing.T) {
	s, runner := newPHPExtServer(t)
	store := s.stateStore()
	if err := store.WriteEnv(state.EnvInput{
		Family: "debian", OSID: "ubuntu", OSVersion: "24.04",
		NginxDir: "/etc/nginx", WebUser: "www-data",
		PHP: []state.PHP{{Ver: "8.4", FPMService: "php8.4-fpm"}},
	}); err != nil {
		t.Fatal(err)
	}
	runner.out["apt list --all-versions php8.4-*"] = []byte("php8.4-redis/stable 6.0 amd64\n")
	runner.out["apt-cache policy php8.4-redis"] = []byte("php8.4-redis:\n  Candidate: 6.0\n")
	runner.out["dpkg-query -W -f=${db:Status-Status}\t${Package}\t${Version}\\n"] = []byte("installed\tphp8.4-mysql\t8.4.15\n")
	runner.out["dpkg-query -L -- php8.4-mysql"] = []byte("/usr/lib/php/20240924/pdo_mysql.so\n")

	wantCode(t, do(s, rpc.ActionPHPPackages, rpc.PHPVersionArgs{PHP: "8.3"}), rpc.CodeInvalidArgs)
	response := do(s, rpc.ActionPHPPackages, rpc.PHPVersionArgs{PHP: "8.4"})
	wantCode(t, response, "")
	var catalog packages.Catalog
	if err := json.Unmarshal(response.Data, &catalog); err != nil {
		t.Fatal(err)
	}
	if len(catalog.Available) != 1 || catalog.Available[0].Name != "php8.4-redis" ||
		len(catalog.Installed) != 1 || catalog.Installed[0].Name != "php8.4-mysql" || catalog.Installed[0].Removable {
		t.Fatalf("unexpected package catalog: %+v", catalog)
	}
}
