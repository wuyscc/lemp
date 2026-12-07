package stack

import (
	"reflect"
	"strings"
	"testing"

	"meow/internal/core/state"
)

type stubServiceDistro struct {
	prefix string
}

func (s stubServiceDistro) PHPFPMService(ver string) string {
	return s.prefix + ver + "-fpm"
}

func TestServiceUnits(t *testing.T) {
	env := &state.Env{
		DB: state.DB{Engine: "mariadb", Service: "mariadb"},
		PHP: []state.PHP{
			{Ver: "8.3", FPMService: "php8.3-fpm"},
			{Ver: "8.2", FPMService: "php8.2-fpm"},
		},
	}

	got := ServiceUnits(env, nil)
	want := []string{"nginx", "mariadb", "php8.3-fpm", "php8.2-fpm"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ServiceUnits(env, nil) = %v, want %v", got, want)
	}

	gotWithDistro := ServiceUnits(env, stubServiceDistro{prefix: "php"})
	if !reflect.DeepEqual(gotWithDistro, want) {
		t.Errorf("ServiceUnits(env, distro) = %v, want %v", gotWithDistro, want)
	}

	if gotNil := ServiceUnits(nil, nil); !reflect.DeepEqual(gotNil, []string{"nginx"}) {
		t.Errorf("ServiceUnits(nil, nil) = %v, want [nginx]", gotNil)
	}

	envEngineOnly := &state.Env{DB: state.DB{Engine: "mysql"}}
	if got := ServiceUnits(envEngineOnly, nil); !reflect.DeepEqual(got, []string{"nginx", "mysql"}) {
		t.Errorf("ServiceUnits(engine fallback) = %v, want [nginx mysql]", got)
	}
}

func TestResolveServiceUnits(t *testing.T) {
	fullEnv := &state.Env{
		DB: state.DB{Engine: "mariadb", Service: "mariadb"},
		PHP: []state.PHP{
			{Ver: "8.3", FPMService: "php8.3-fpm"},
			{Ver: "8.2", FPMService: "php8.2-fpm"},
		},
	}
	emptyEnv := &state.Env{}

	tests := []struct {
		name    string
		env     *state.Env
		distro  StatusDistro
		target  string
		want    []string
		wantErr string
	}{
		{
			name:   "nginx alias",
			env:    fullEnv,
			target: "nginx",
			want:   []string{"nginx"},
		},
		{
			name:   "nginx alias trimmed",
			env:    emptyEnv,
			target: "  nginx \n",
			want:   []string{"nginx"},
		},
		{
			name:   "db alias",
			env:    fullEnv,
			target: "db",
			want:   []string{"mariadb"},
		},
		{
			name:   "db alias engine fallback",
			env:    &state.Env{DB: state.DB{Engine: "mysql"}},
			target: "db",
			want:   []string{"mysql"},
		},
		{
			name:    "db alias missing",
			env:     emptyEnv,
			target:  "db",
			wantErr: "no database service is installed",
		},
		{
			name:    "db alias nil env",
			env:     nil,
			target:  "db",
			wantErr: "no database service is installed",
		},
		{
			name:   "php alias",
			env:    fullEnv,
			target: "php",
			want:   []string{"php8.3-fpm", "php8.2-fpm"},
		},
		{
			name:   "php alias with distro",
			env:    &state.Env{PHP: []state.PHP{{Ver: "8.4"}}},
			distro: stubServiceDistro{prefix: "php-"},
			target: "php",
			want:   []string{"php-8.4-fpm"},
		},
		{
			name:    "php alias missing",
			env:     emptyEnv,
			target:  "php",
			wantErr: "no PHP-FPM service is installed",
		},
		{
			name:    "php alias nil env",
			env:     nil,
			target:  "php",
			wantErr: "no PHP-FPM service is installed",
		},
		{
			name:   "explicit unit",
			env:    fullEnv,
			target: "php8.3-fpm",
			want:   []string{"php8.3-fpm"},
		},
		{
			name:    "empty target",
			env:     fullEnv,
			target:  "",
			wantErr: "invalid service unit",
		},
		{
			name:    "whitespace only target",
			env:     fullEnv,
			target:  "   \t\n ",
			wantErr: "invalid service unit",
		},
		{
			name:    "target with space",
			env:     fullEnv,
			target:  "bad unit",
			wantErr: "invalid service unit",
		},
		{
			name:    "target with newline",
			env:     fullEnv,
			target:  "bad\nunit",
			wantErr: "invalid service unit",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveServiceUnits(tc.env, tc.distro, tc.target)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ResolveServiceUnits(%q) err = %v, want substring %q", tc.target, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveServiceUnits(%q) unexpected err: %v", tc.target, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ResolveServiceUnits(%q) = %v, want %v", tc.target, got, tc.want)
			}
		})
	}
}
