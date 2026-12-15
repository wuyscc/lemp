package server

import (
	"database/sql"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/auth"
)

const (
	searchMinQ     = 2
	searchMaxQ     = 64
	searchPerGroup = 5
	searchTotal    = 20
)

// SearchResult is one hit of the command palette search.
type SearchResult struct {
	Type     string `json:"type"` // site | database | db_user | backup_job
	ID       int64  `json:"id"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	Href     string `json:"href"`
}

type searchGroup struct {
	typ, sql string
	href     func(id int64) string
}

// Registry only (no helper), so search works while the helper is down.
// Sites come first, from the site records (see siteHits); certificates are
// not searched: the list needs the helper.
var searchGroups = []searchGroup{
	{"database", `SELECT id, name, charset FROM databases WHERE name LIKE ? ESCAPE '\' ORDER BY name LIMIT ?`,
		func(int64) string { return "/databases" }},
	{"db_user", `SELECT id, name, host FROM db_users WHERE name LIKE ? ESCAPE '\' ORDER BY name LIMIT ?`,
		func(int64) string { return "/databases?tab=users" }},
	{"backup_job", `SELECT j.id, s.domain, j.schedule FROM backup_jobs j JOIN sites s ON s.id = j.site_id WHERE s.domain LIKE ? ESCAPE '\' ORDER BY s.domain, j.id LIMIT ?`,
		func(int64) string { return "/backups" }},
}

func likeArg(q string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
}

func search(db *sql.DB, records *siteRecords) fiber.Handler {
	return func(c fiber.Ctx) error {
		q := strings.TrimSpace(c.Query("q"))
		if n := utf8.RuneCountInString(q); n < searchMinQ || n > searchMaxQ {
			return invalid(api.FieldError{Field: "q", Message: "must be 2-64 characters"})
		}
		out, err := siteHits(records, actingUser(c), q, min(searchPerGroup, searchTotal))
		if err != nil {
			return err
		}
		arg := likeArg(q)
		for _, g := range searchGroups {
			if len(out) >= searchTotal {
				break
			}
			limit := min(searchPerGroup, searchTotal-len(out))
			rows, err := db.Query(g.sql, arg, limit)
			if err != nil {
				return err
			}
			for rows.Next() {
				r := SearchResult{Type: g.typ}
				if err := rows.Scan(&r.ID, &r.Title, &r.Subtitle); err != nil {
					rows.Close()
					return err
				}
				r.Href = g.href(r.ID)
				out = append(out, r)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
		}
		return api.OK(c, out)
	}
}

// siteHits are the first limit sites, by domain, whose domain contains q.
func siteHits(records *siteRecords, u *auth.User, q string, limit int) ([]SearchResult, error) {
	sites, _, err := records.list(u, api.ListQuery{Page: 1, PerPage: limit, Q: q, Sort: api.Sort{Field: "domain"}})
	if err != nil {
		return nil, err
	}
	out := make([]SearchResult, 0, len(sites))
	for _, st := range sites {
		sub := st.Status + " · static"
		if st.PHPVersion != "" {
			sub = st.Status + " · PHP " + st.PHPVersion
		}
		out = append(out, SearchResult{Type: "site", ID: st.ID, Title: st.Domain, Subtitle: sub, Href: "/sites/" + strconv.FormatInt(st.ID, 10)})
	}
	return out, nil
}
