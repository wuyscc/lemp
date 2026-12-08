package ui

import "slices"

// Selection holds the current choice for a single- or multiple-choice menu.
// An empty initial selection leaves a multiple-choice menu unchecked.
type Selection struct {
	options []Option
	checked []bool
	cursor  int
}

// NewSelection starts the cursor at the first supplied choice when it exists.
func NewSelection(options []Option, initial []string, multiple bool) Selection {
	s := Selection{options: options}
	if len(initial) > 0 {
		s.cursor = defaultIndex(options, initial[0])
	}
	if multiple {
		s.checked = make([]bool, len(options))
		for i, option := range options {
			s.checked[i] = slices.Contains(initial, option.Value)
		}
	}
	return s
}

func defaultIndex(options []Option, value string) int {
	for i, option := range options {
		if option.Value == value {
			return i
		}
	}
	return 0
}

func (s Selection) Cursor() int            { return s.cursor }
func (s Selection) Checked(index int) bool { return s.checked != nil && s.checked[index] }

func (s *Selection) Move(delta int) {
	if n := len(s.options); n != 0 {
		s.cursor = ((s.cursor+delta)%n + n) % n
	}
}

func (s *Selection) Toggle() {
	if len(s.checked) != 0 {
		s.checked[s.cursor] = !s.checked[s.cursor]
	}
}

// Values returns accepted choices in display order. With no checked options
// in a multiple-choice menu, it returns nil.
func (s Selection) Values() []string {
	if len(s.options) == 0 {
		return nil
	}
	if s.checked == nil {
		return []string{s.options[s.cursor].Value}
	}
	var values []string
	for i, option := range s.options {
		if s.checked[i] {
			values = append(values, option.Value)
		}
	}
	return values
}
