package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"meow/internal/core/sys"
	"meow/internal/core/ui"
	"meow/internal/core/versions"
)

type installPHPFixture struct{ versions.Distro }

func (installPHPFixture) Info() sys.OSInfo {
	return sys.OSInfo{ID: "fixture", Major: 1, Arch: "amd64", Codename: "stable"}
}

func (installPHPFixture) PHPRequiredPackages(version string) []string {
	return []string{"php" + version + "-fpm"}
}

func TestAdvancedInstallPHPRequiresAcknowledgement(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"php.fixture1.rows":                     "8.4|false|2099-12-31|2024-01-01|y\n",
		"php-legacy-amd64-stable.fixture1.rows": "5.6|false|2018-12-31|2014-01-01|y\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	finder := &versions.Finder{Distro: installPHPFixture{}, CacheDir: root, Now: time.Now}
	env := &cliEnv{ctx: context.Background(), getenv: func(string) string { return "" }}
	for _, ack := range []string{"n", "y", "cancel", "install"} {
		t.Run(ack, func(t *testing.T) {
			var out bytes.Buffer
			p := &ui.Prompter{
				UI:     ui.New(ui.Options{Out: &out, Err: &out}),
				In:     strings.NewReader("2\n1,2\n" + ack + "\n\n"),
				Getenv: env.getenv,
			}
			got, err := env.selectInstallPHP(finder, p, true)
			if !strings.Contains(out.String(), "Selected legacy PHP has reached end of upstream support") {
				t.Fatal("legacy selection did not request acknowledgement")
			}
			if ack == "cancel" || ack == "n" {
				if !errors.Is(err, ui.ErrPromptCancelled) {
					t.Fatalf("expected cancellation, got %v", err)
				}
			} else if err != nil || !slices.Equal(got.versions, []string{"8.4", "5.6"}) || !slices.Equal(got.allowEOL, []string{"5.6"}) {
				t.Fatalf("legacy selection = %v, err = %v", got, err)
			}
		})
	}
}
