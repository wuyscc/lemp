package auth

// Role is what a panel user may do. The zero value is not a role: users read
// from the database always carry one of the constants below.
type Role string

const (
	RoleAdmin    Role = "admin"    // everything, including users and server-wide settings
	RoleOperator Role = "operator" // sites and their data, no server-wide settings
	RoleViewer   Role = "viewer"   // read-only
)

// Valid reports whether r is a known role.
func (r Role) Valid() bool { return r == RoleAdmin || r == RoleOperator || r == RoleViewer }

// CanWrite reports whether the role may change anything at all.
func (r Role) CanWrite() bool { return r == RoleAdmin || r == RoleOperator }

// userColumns are the columns scanUser reads, in order. Every query that
// builds a User selects them from a join that aliases the users table as u.
const userColumns = `u.id, u.username, u.must_change, u.totp_enabled,
	(SELECT COUNT(*) FROM passkeys p WHERE p.user_id = u.id), u.role, u.disabled`

// scanDest lists the User fields in userColumns order.
func (u *User) scanDest() []any {
	return []any{&u.ID, &u.Username, &u.MustChange, &u.TOTP, &u.PasskeyCount, &u.Role, &u.Disabled}
}
