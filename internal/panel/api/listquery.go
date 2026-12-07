package api

import (
	"strings"

	"github.com/gofiber/fiber/v3"
)

const (
	DefaultPerPage = 20
	MaxPerPage     = 100
)

type Sort struct {
	Field string
	Desc  bool
}

type ListQuery struct {
	Page    int
	PerPage int
	Q       string
	Sort    Sort
	Filter  map[string]string
}

// ParseList reads ?page&per_page&q&sort=-field&filter[key]=v.
// Only sort fields and filter keys in the allowlists are accepted, so values can go straight into SQL identifiers.
func ParseList(c fiber.Ctx, sortable, filterable []string, defaultSort string) (ListQuery, error) {
	q := ListQuery{Page: 1, PerPage: DefaultPerPage, Q: strings.TrimSpace(c.Query("q")), Filter: map[string]string{}}
	var bad []FieldError
	if v := c.Query("page"); v != "" {
		n, ok := atoi(v)
		if !ok || n < 1 {
			bad = append(bad, FieldError{"page", "must be a positive integer"})
		} else {
			q.Page = n
		}
	}
	if v := c.Query("per_page"); v != "" {
		n, ok := atoi(v)
		if !ok || n < 1 || n > MaxPerPage {
			bad = append(bad, FieldError{"per_page", "must be between 1 and 100"})
		} else {
			q.PerPage = n
		}
	}
	s := c.Query("sort", defaultSort)
	q.Sort = Sort{Field: strings.TrimPrefix(s, "-"), Desc: strings.HasPrefix(s, "-")}
	if q.Sort.Field != "" && !contains(sortable, q.Sort.Field) {
		bad = append(bad, FieldError{"sort", "unsupported sort field"})
	}
	for _, k := range filterable {
		if v := c.Query("filter[" + k + "]"); v != "" {
			q.Filter[k] = v
		}
	}
	if len(bad) > 0 {
		return q, &Error{Status: fiber.StatusUnprocessableEntity, Code: "invalid_query", Message: "invalid query parameters", Fields: bad}
	}
	return q, nil
}

func (q ListQuery) Offset() int { return (q.Page - 1) * q.PerPage }

func (q ListQuery) Meta(total int) *Meta {
	pages := (total + q.PerPage - 1) / q.PerPage
	return &Meta{Page: q.Page, PerPage: q.PerPage, Total: total, TotalPages: pages}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func atoi(s string) (int, bool) {
	n := 0
	if s == "" || len(s) > 9 {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, true
}
