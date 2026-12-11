package ui

import (
	"slices"
	"testing"
)

func TestSelectionMenuReturnsCheckedOptionsInDisplayOrder(t *testing.T) {
	menu := newSelectionMenu(NewSelection(opts, []string{"b"}, true), false)
	menu.apply(menuDown)
	menu.apply(menuToggle)
	menu.apply(menuUp)
	menu.apply(menuUp)
	menu.apply(menuToggle)
	if action, _ := menu.apply(menuDown); action != menuRedraw {
		t.Fatalf("moving the cursor requested action %v", action)
	}
	action, got := menu.apply(menuAccept)
	if action != menuDone || !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("accept returned %v, %v", action, got)
	}
}

func TestSelectionMenuRequiresAtLeastOneCheckedOption(t *testing.T) {
	menu := newSelectionMenu(NewSelection(opts, []string{"b"}, true), false)
	menu.apply(menuToggle)
	if action, _ := menu.apply(menuAccept); action != menuEmpty {
		t.Fatalf("accepting an empty selection requested action %v", action)
	}
}

func TestSelectionUsesDisplayOrderAndAllowsNoInitialChecks(t *testing.T) {
	selection := NewSelection(opts, []string{"c", "a"}, true)
	if selection.Cursor() != 2 || !slices.Equal(selection.Values(), []string{"a", "c"}) {
		t.Fatalf("restored selection has cursor %d and values %v", selection.Cursor(), selection.Values())
	}
	selection = NewSelection(opts, nil, true)
	menu := newSelectionMenu(selection, false)
	if len(selection.Values()) != 0 || len(menu.Values()) != 0 {
		t.Fatalf("selection without a default returned %v (wizard) and %v (terminal)", selection.Values(), menu.Values())
	}
}

func TestSelectionMenuWrapsAndScrollsToCursor(t *testing.T) {
	options := make([]Option, 10)
	options[9].Value = "last"
	menu := newSelectionMenu(NewSelection(options, nil, false), false)
	menu.apply(menuUp)
	if menu.cursor != 9 || menu.start != 2 {
		t.Fatalf("moving up from first item: cursor = %d, first visible = %d", menu.cursor, menu.start)
	}
	if action, got := menu.apply(menuAccept); action != menuDone || !slices.Equal(got, []string{"last"}) {
		t.Fatalf("accept returned %v, %v", action, got)
	}
	menu.apply(menuDown)
	if menu.cursor != 0 || menu.start != 0 {
		t.Fatalf("moving down from last item: cursor = %d, first visible = %d", menu.cursor, menu.start)
	}
}

func TestSelectionMenuConfirmationShortcuts(t *testing.T) {
	options := []Option{{Value: "yes"}, {Value: "no"}}
	menu := newSelectionMenu(NewSelection(options, []string{"no"}, false), true)
	for key, want := range map[menuKey]string{menuAccept: "no", menuYes: "yes", menuNo: "no"} {
		if action, got := menu.apply(key); action != menuDone || !slices.Equal(got, []string{want}) {
			t.Fatalf("key %v returned %v, %v", key, action, got)
		}
	}
	single := newSelectionMenu(NewSelection(options, nil, false), false)
	if action, _ := single.apply(menuYes); action != menuWait {
		t.Fatalf("typing yes in an ordinary single-choice menu requested action %v", action)
	}
}
