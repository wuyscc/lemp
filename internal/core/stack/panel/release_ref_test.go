package panel

import (
	"testing"

	"meow/internal/core/buildinfo"
)

func TestPanelReleaseRefFollowsMeowRelease(t *testing.T) {
	saved := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = saved })
	for version, want := range map[string]string{
		"v1.4.0":            "v1.4.0",
		"dev":               "",
		"v1.4.0-3-gabc1234": "",
		"v1.4.0-dirty":      "",
	} {
		buildinfo.Version = version
		if got := panelReleaseRef(); got != want {
			t.Errorf("version %q: ref = %q, want %q", version, got, want)
		}
	}
}
