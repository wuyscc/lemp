package sys

import (
	"context"
	"errors"
	"testing"
)

func TestIsNFTTableLine(t *testing.T) {
	for line, want := range map[string]bool{
		"table inet meow_host {":  true,
		"  table ip filter {":     true,
		"chain input {":           false,
		"":                        false,
		"comment \"table foo\"":   false,
	} {
		if got := IsNFTTableLine(line); got != want {
			t.Errorf("IsNFTTableLine(%q) = %v, want %v", line, got, want)
		}
	}
}

func TestNFTRulesetActive(t *testing.T) {
	ctx := context.Background()

	f := NewFake()
	f.On("nft list ruleset", Result{Stdout: []byte("table inet meow_host {\n}\n")}, nil)
	active, err := NFTRulesetActive(ctx, f)
	if err != nil || !active {
		t.Fatalf("active=%v err=%v, want true nil", active, err)
	}

	f.On("nft list ruleset", Result{Stdout: []byte("\n")}, nil)
	active, err = NFTRulesetActive(ctx, f)
	if err != nil || active {
		t.Fatalf("active=%v err=%v, want false nil", active, err)
	}

	f.On("nft list ruleset", Result{}, errors.New("not found"))
	active, err = NFTRulesetActive(ctx, f)
	if err != nil || active {
		t.Fatalf("active=%v err=%v, want false nil", active, err)
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := NFTRulesetActive(cctx, f); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}
