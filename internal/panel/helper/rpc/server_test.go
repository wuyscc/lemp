package rpc

import (
	"reflect"
	"testing"

	"meow/internal/core/state"
)

func TestNormalizeServiceState(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"active", "active"},
		{"reloading", "active"},
		{"activating", "active"},
		{"  active\n", "active"},
		{"\tactivating ", "active"},
		{"failed", "failed"},
		{" failed ", "failed"},
		{"inactive", "inactive"},
		{"deactivating", "inactive"},
		{"unknown", "inactive"},
		{"", "inactive"},
		{"   ", "inactive"},
	}
	for _, tc := range cases {
		if got := NormalizeServiceState(tc.raw); got != tc.want {
			t.Errorf("NormalizeServiceState(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestServices(t *testing.T) {
	t.Run("nginx only", func(t *testing.T) {
		got := Services(nil, state.DB{})
		want := []UnitInfo{{Unit: "nginx", Name: "nginx", Kind: "nginx"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("php and db with engine", func(t *testing.T) {
		phps := []PHPVersionInfo{
			{Version: "8.3", FPMService: "php8.3-fpm"},
			{Version: "8.2", FPMService: ""},
			{Version: "8.4", FPMService: "php8.4-fpm"},
		}
		db := state.DB{Engine: "MariaDB", Service: "mariadb"}
		got := Services(phps, db)
		want := []UnitInfo{
			{Unit: "nginx", Name: "nginx", Kind: "nginx"},
			{Unit: "php8.3-fpm", Name: "PHP 8.3 FPM", Kind: "php-fpm"},
			{Unit: "php8.4-fpm", Name: "PHP 8.4 FPM", Kind: "php-fpm"},
			{Unit: "mariadb", Name: "MariaDB", Kind: "database"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("db without engine falls back to service", func(t *testing.T) {
		got := Services(nil, state.DB{Service: "mysql"})
		want := []UnitInfo{
			{Unit: "nginx", Name: "nginx", Kind: "nginx"},
			{Unit: "mysql", Name: "mysql", Kind: "database"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})
}

func TestServicesFromEnv(t *testing.T) {
	t.Run("nil env", func(t *testing.T) {
		got := ServicesFromEnv(nil)
		want := []UnitInfo{{Unit: "nginx", Name: "nginx", Kind: "nginx"}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	})

	t.Run("populated env", func(t *testing.T) {
		env := &state.Env{
			PHP: []state.PHP{
				{Ver: "8.3", FPMService: "php8.3-fpm"},
				{Ver: "8.4", FPMService: "php8.4-fpm"},
			},
			DB: state.DB{Engine: "MySQL", Service: "mysqld"},
		}
		got := ServicesFromEnv(env)
		want := []UnitInfo{
			{Unit: "nginx", Name: "nginx", Kind: "nginx"},
			{Unit: "php8.3-fpm", Name: "PHP 8.3 FPM", Kind: "php-fpm"},
			{Unit: "php8.4-fpm", Name: "PHP 8.4 FPM", Kind: "php-fpm"},
			{Unit: "mysqld", Name: "MySQL", Kind: "database"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}

		wantUnits := []string{"nginx", "php8.3-fpm", "php8.4-fpm", "mysqld"}
		if gotUnits := Units(env); !reflect.DeepEqual(gotUnits, wantUnits) {
			t.Fatalf("Units() = %v, want %v", gotUnits, wantUnits)
		}
	})
}
