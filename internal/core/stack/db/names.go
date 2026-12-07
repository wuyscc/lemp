package db

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

// SQL safety model. Every statement is built from typed, validated fields:
//   - Identifiers (database and user names) must match identRe: lowercase
//     ASCII letters, digits and '_'. They are then backtick-quoted (databases)
//     or single-quoted (user names in 'user'@'host'); no character in the
//     allowlist can end a quoted token, start a comment or escape anything.
//   - In GRANT/REVOKE, '_' in a database name is a LIKE wildcard ("shop_a"
//     would also match "shopXa"), so it is escaped as "\_" there.
//   - Hosts are validated addresses or DNS names; privileges come from an allowlist and are
//     always scoped to one database (`db`.*): never global, never GRANT OPTION.
//   - Passwords: neither engine accepts a hex literal (X'..') in IDENTIFIED BY
//     (the grammar wants a quoted string), so instead the password alphabet is
//     restricted to printable ASCII without space, quotes ('"`) and backslash.
//     A single-quoted literal of such a string cannot be terminated or escaped
//     early regardless of sql_mode (NO_BACKSLASH_ESCAPES, ANSI_QUOTES) or
//     connection charset, so it is embedded verbatim.
//   - GRANT never creates accounts: on MariaDB every GRANT script first adds
//     NO_AUTO_CREATE_USER to the session sql_mode (MySQL 8 never auto-creates
//     and has no such mode). A revoke is two statements (ALL PRIVILEGES, then
//     GRANT OPTION, which ALL does not cover), each in its own client run,
//     and only ERROR 1141 ("no such grant") is tolerated.
//   - SQL goes to the client on stdin, never in argv. Client output is never
//     returned in errors: failures report only "ERROR <n> (<sqlstate>)" so a
//     password quoted back in an error message cannot leak.

const (
	MinPassword = 8
	MaxPassword = 128
	MaxIdent    = 32
)

// namePattern and passwordPattern are the regex sources of the name and
// password rules. They are written in the subset RE2 and JavaScript share, and
// shipped to the web in Rules, so the UI validates with the very same text.
var (
	namePattern     = fmt.Sprintf(`^[a-z][a-z0-9_]{0,%d}$`, MaxIdent-1)
	passwordPattern = fmt.Sprintf(`^[A-Za-z0-9!#$%%&()*+,./:;<=>?@\[\]^_{|}~-]{%d,%d}$`, MinPassword, MaxPassword)
)

var (
	identRe = regexp.MustCompile(namePattern)
	passRe  = regexp.MustCompile(passwordPattern)
	sqlErr  = regexp.MustCompile(`ERROR ([0-9]{4,5}) \(([0-9A-Z]{5})\)`)
)

// reserved names that may never be used as a database or user name: system
// schemas and accounts (others like mariadb.sys or debian-sys-maint already
// fail identRe).
var reserved = []string{"mysql", "information_schema", "performance_schema", "sys", "test",
	"root", "mariadb", "public", "none"}

// ReservedPrefix: legacy installs seed mysql.db with `test\_%` rows open to
// every account, so no managed database may start with it.
const ReservedPrefix = "test_"

// ReservedNames lists the denied names (for UI hints).
func ReservedNames() []string { return slices.Clone(reserved) }

// Hosts are the only hosts a managed user may connect from.
var Hosts = []string{"localhost", "127.0.0.1"}

// Charsets maps each allowed charset to its allowed collations; the first is the default.
var Charsets = map[string][]string{
	"utf8mb4": {"utf8mb4_unicode_ci", "utf8mb4_general_ci", "utf8mb4_unicode_520_ci", "utf8mb4_bin"},
	"latin1":  {"latin1_swedish_ci", "latin1_general_ci", "latin1_bin"},
}

// PresetNames lists the presets in display order.
var PresetNames = []string{"read_only", "read_write", "all"}

// Presets maps preset names to the privilege list granted on `db`.*.
var Presets = map[string]string{
	"read_only":  "SELECT, SHOW VIEW",
	"read_write": "SELECT, INSERT, UPDATE, DELETE, CREATE TEMPORARY TABLES, LOCK TABLES, EXECUTE, SHOW VIEW",
	"all":        "ALL PRIVILEGES",
}

// PrivilegeList is the allowlist for custom privilege sets, in the order
// they are emitted. It has no ALL, GRANT OPTION, FILE, PROCESS, SUPER, ...
var PrivilegeList = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "DROP", "ALTER", "INDEX",
	"REFERENCES", "CREATE TEMPORARY TABLES", "LOCK TABLES", "EXECUTE", "CREATE VIEW", "SHOW VIEW",
	"TRIGGER", "EVENT", "CREATE ROUTINE", "ALTER ROUTINE"}

func ValidName(n string) bool {
	return identRe.MatchString(n) && !slices.Contains(reserved, n) && !strings.HasPrefix(n, ReservedPrefix)
}
func ValidUser(n string) bool     { return identRe.MatchString(n) && !slices.Contains(reserved, n) }
func ValidPassword(p string) bool { return passRe.MatchString(p) }

var dottedNumericHost = regexp.MustCompile(`^[0-9.]+$`)

var hostLabel = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

func ValidHost(h string) bool {
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.Zone() == ""
	}
	if len(h) == 0 || len(h) > 253 || strings.Contains(h, ":") || dottedNumericHost.MatchString(h) {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if !hostLabel.MatchString(label) {
			return false
		}
	}
	return true
}
func ValidCollation(charset, collation string) bool {
	return slices.Contains(Charsets[charset], collation)
}

// Privileges is what a grant gives on one database: a preset name or a list
// from PrivilegeList (exactly one of the two).
type Privileges struct {
	Preset string
	List   []string
}

// ParsePrivileges reads "read_only|read_write|all" or a comma separated list
// such as "SELECT,INSERT" (case-insensitive).
func ParsePrivileges(s string) (Privileges, error) {
	if _, ok := Presets[s]; ok {
		return Privileges{Preset: s}, nil
	}
	var list []string
	for _, p := range strings.Split(s, ",") {
		list = append(list, strings.ToUpper(strings.Join(strings.Fields(p), " ")))
	}
	p := Privileges{List: list}
	if _, err := p.sql(); err != nil {
		return Privileges{}, err
	}
	return p, nil
}

// Canonical is the stable text form: the preset name, or the allowlisted
// privileges in canonical order joined by ", ". ParsePrivileges reads it back.
func (p Privileges) Canonical() (string, error) {
	if p.Preset != "" && len(p.List) == 0 {
		if _, ok := Presets[p.Preset]; ok {
			return p.Preset, nil
		}
	}
	return p.sql()
}

// sql is the privilege list for GRANT.
func (p Privileges) sql() (string, error) {
	if p.Preset != "" {
		if len(p.List) != 0 {
			return "", invalid("give a preset or a privilege list, not both")
		}
		s, ok := Presets[p.Preset]
		if !ok {
			return "", invalid("privileges must be read_only, read_write or all")
		}
		return s, nil
	}
	if len(p.List) == 0 {
		return "", invalid("privileges must be read_only, read_write or all")
	}
	for _, v := range p.List {
		if !slices.Contains(PrivilegeList, v) {
			return "", invalid("unsupported privilege " + printable(v))
		}
	}
	var out []string
	for _, v := range PrivilegeList { // canonical order, duplicates dropped
		if slices.Contains(p.List, v) {
			out = append(out, v)
		}
	}
	return strings.Join(out, ", "), nil
}

// ClassifyLive maps the privilege names a server reports on one database to
// the registry's form: "all" when the set matches or exceeds the all preset
// (ALL PRIVILEGES, or every allowlisted privilege), else a preset name when the
// set equals one, else the canonical allowlisted list. ok is false when the set
// holds privileges outside the allowlist (or is empty), so it cannot be
// expressed.
func ClassifyLive(names []string) (string, bool) {
	set := map[string]bool{}
	for _, n := range names {
		n = strings.ToUpper(n)
		if !slices.Contains(PrivilegeList, n) && n != "ALL PRIVILEGES" {
			continue
		}
		set[n] = true
	}
	if set["ALL PRIVILEGES"] || len(set) == len(PrivilegeList) {
		return "all", true
	}
	for _, n := range names {
		if !slices.Contains(PrivilegeList, strings.ToUpper(n)) {
			return "", false
		}
	}
	p, err := ParsePrivileges(strings.Join(names, ","))
	if err != nil {
		return "", false
	}
	c, _ := p.Canonical()
	for _, name := range []string{"read_write", "read_only"} {
		if pp, err := ParsePrivileges(Presets[name]); err == nil {
			if pc, _ := pp.Canonical(); pc == c {
				return name, true
			}
		}
	}
	return c, true
}

func printable(s string) string {
	if len(s) > 40 {
		s = s[:40]
	}
	return strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return '?'
		}
		return r
	}, s)
}

// Account quotes user@host. Both must already be validated.
func Account(user, host string) string { return "'" + user + "'@'" + host + "'" }

// GrantDB quotes a database name for GRANT/REVOKE, escaping the '_' wildcard.
func GrantDB(name string) string { return "`" + strings.ReplaceAll(name, "_", `\_`) + "`.*" }

// NoAutoCreateUser stops a MariaDB GRANT from creating a missing account.
const NoAutoCreateUser = "SET SESSION sql_mode = CONCAT_WS(',', NULLIF(@@sql_mode, ''), 'NO_AUTO_CREATE_USER');\n"

// Rules is the DB rule set the REST layer ships to the web (inside GET
// /db-server), so the UI validates with these values instead of copies.
type Rules struct {
	Charsets        map[string][]string `json:"charsets"`
	Hosts           []string            `json:"hosts"`
	Presets         []string            `json:"privileges"`
	PrivilegeList   []string            `json:"privilege_list"`
	ReservedNames   []string            `json:"reserved_names"`
	ReservedPrefix  string              `json:"reserved_db_prefix"`
	Password        PasswordRules       `json:"password"`
	NamePattern     string              `json:"name_pattern"`
	PasswordPattern string              `json:"password_pattern"`
}

type PasswordRules struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// GetRules returns the current rules.
func GetRules() Rules {
	return Rules{Charsets: Charsets, Hosts: slices.Clone(Hosts), Presets: slices.Clone(PresetNames),
		PrivilegeList: slices.Clone(PrivilegeList), ReservedNames: ReservedNames(), ReservedPrefix: ReservedPrefix,
		Password: PasswordRules{MinPassword, MaxPassword}, NamePattern: namePattern, PasswordPattern: passwordPattern}
}
