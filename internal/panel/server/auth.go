package server

import (
	"encoding/json"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/auth"
)

const (
	cookieName = "lemp_session"
	userKey    = "user"
	tokenKey   = "api_token" // *auth.APIToken when the request used a bearer token
)

// bearer returns the token of an "Authorization: Bearer" header, if any.
func bearer(c fiber.Ctx) (string, bool) {
	h := c.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:]), true
	}
	return "", false
}

type loginReq struct {
	Username string `json:"username" validate:"required,max=64"`
	Password string `json:"password" validate:"required,max=256"`
}

type passwordReq struct {
	Current string `json:"current" validate:"required,max=256"`
	New     string `json:"new" validate:"required,min=12,max=256"`
}

type usernameReq struct {
	Current  string `json:"current" validate:"required,max=256"`
	Username string `json:"username" validate:"required,min=2,max=64"`
}

// csrfGuard requires a custom header on state-changing requests; browsers cannot send it cross-site without CORS.
func csrfGuard(c fiber.Ctx) error {
	switch c.Method() {
	case fiber.MethodGet, fiber.MethodHead, fiber.MethodOptions:
		return c.Next()
	}
	// A bearer token is not an ambient credential, so a cross-site request cannot carry it:
	// no CSRF header needed. Login and 2FA completion stay cookie-style and always need it.
	if _, ok := bearer(c); ok && !strings.HasPrefix(c.Path(), "/api/v1/auth/login") {
		return c.Next()
	}
	if c.Get("X-Requested-With") != "meow-panel" {
		return api.Err(fiber.StatusForbidden, "csrf", "missing X-Requested-With header")
	}
	return c.Next()
}

func requireAuth(a *auth.Service) fiber.Handler {
	return func(c fiber.Ctx) error {
		var u *auth.User
		var err error
		if plain, ok := bearer(c); ok { // a bearer header never falls back to the cookie
			var t *auth.APIToken
			if u, t, err = a.TokenAuth(plain); err == nil {
				if t.Scope == auth.ScopeRead && c.Method() != fiber.MethodGet && c.Method() != fiber.MethodHead {
					return api.Err(fiber.StatusForbidden, "insufficient_scope", "this token is read-only")
				}
				c.Locals(tokenKey, t)
			}
		} else {
			u, err = a.Session(c.Cookies(cookieName))
		}
		if errors.Is(err, auth.ErrUnauthenticated) {
			return api.Err(fiber.StatusUnauthorized, "unauthenticated", "login required")
		} else if err != nil {
			return err
		}
		c.Locals(userKey, u)
		if !u.Role.CanWrite() && c.Method() != fiber.MethodGet && c.Method() != fiber.MethodHead && !viewerMayPost[c.Method()+" "+c.Path()] {
			return api.Err(fiber.StatusForbidden, "forbidden", "your role is read-only")
		}
		if u.MustChange && !mustChangeAllowed[c.Method()+" "+c.Path()] {
			return api.Err(fiber.StatusForbidden, "password_change_required", "change your password first")
		}
		return c.Next()
	}
}

// sessionOnly rejects API tokens: the routes behind it (passwords, 2FA, token and session
// management) need a logged-in browser session.
func sessionOnly(c fiber.Ctx) error {
	if c.Locals(tokenKey) != nil {
		return api.Err(fiber.StatusForbidden, "session_required", "API tokens cannot use this endpoint")
	}
	return c.Next()
}

// viewerMayPost are the state-changing routes a read-only user still needs:
// leaving, and managing their own account.
var viewerMayPost = map[string]bool{
	"POST /api/v1/auth/logout":   true,
	"POST /api/v1/auth/password": true,
}

// actingUser is the user the request runs as, nil when there is none.
func actingUser(c fiber.Ctx) *auth.User {
	u, _ := c.Locals(userKey).(*auth.User)
	return u
}

// requireAdmin lets only admins through. Put it behind requireAuth on routes
// that change the server itself or the panel's users.
func requireAdmin(c fiber.Ctx) error {
	if u := actingUser(c); u == nil || u.Role != auth.RoleAdmin {
		return api.Err(fiber.StatusForbidden, "forbidden", "this needs an admin")
	}
	return c.Next()
}

// mustChangeAllowed are the only routes a user with must_change may call.
var mustChangeAllowed = map[string]bool{
	"GET /api/v1/auth/me":               true,
	"POST /api/v1/auth/password":        true,
	"POST /api/v1/auth/logout":          true,
	"GET /api/v1/system/rules":          true,
	"GET /api/v1/system/version":        true,
	"POST /api/v1/system/version/check": true,
}

func isHTTPSRequest(c fiber.Ctx) bool {
	return c.Protocol() == "https" || strings.EqualFold(c.Get("X-Forwarded-Proto"), "https")
}

func setSessionCookie(c fiber.Ctx, value string, maxAge time.Duration) {
	c.Cookie(&fiber.Cookie{Name: cookieName, Value: value, Path: "/", MaxAge: int(maxAge.Seconds()),
		HTTPOnly: true, Secure: isHTTPSRequest(c), SameSite: fiber.CookieSameSiteStrictMode})
}

// ipBanGuard refuses the login routes to a banned client IP before any
// credential is read or checked.
func ipBanGuard(a *auth.Service) fiber.Handler {
	return func(c fiber.Ctx) error {
		if err := a.CheckIPBan(c.IP()); err != nil {
			return loginErr(c, nil, err)
		}
		return c.Next()
	}
}

// loginFailures map the outcomes of a failed login step (ban, password, 2FA
// code, passkey) to API errors and to the audit detail recorded with them.
// The detail is fixed text, never user input.
var loginFailures = []struct {
	err           error
	status        int
	code, message string
	detail        string
}{
	{auth.ErrIPBanned, fiber.StatusTooManyRequests, "ip_banned", "too many failed logins from your address, try again later", "ip banned"},
	{auth.ErrLocked, fiber.StatusTooManyRequests, "locked", "too many failed attempts, try again later", "locked"},
	{auth.ErrInvalidCredentials, fiber.StatusUnauthorized, "invalid_credentials", "invalid username or password", "invalid credentials"},
	{auth.ErrInvalidCode, fiber.StatusUnauthorized, "invalid_code", "invalid code", "invalid code"},
	{auth.ErrInvalidWebAuthn, fiber.StatusUnauthorized, "invalid_passkey", "passkey verification failed", "invalid passkey"},
	{auth.ErrInvalidMFAToken, fiber.StatusUnauthorized, "invalid_mfa_token", "the login expired, sign in again", "invalid mfa token"},
}

// loginErr turns err from a login route into its API error and audits it
// against actor (nil when unknown). Errors that are not login outcomes are
// returned unchanged.
func loginErr(c fiber.Ctx, actor *auth.User, err error) error {
	for _, f := range loginFailures {
		if errors.Is(err, f.err) {
			auditActor(c, actor, f.detail)
			return api.Err(f.status, f.code, f.message)
		}
	}
	return err
}

func login(a *auth.Service) fiber.Handler {
	return func(c fiber.Ctx) error {
		in, err := api.Bind[loginReq](c)
		if err != nil {
			return err
		}
		res, err := a.Authenticate(in.Username, c.IP(), in.Password)
		if err != nil {
			return loginErr(c, attemptedUser(a, in.Username), err)
		}
		if res.MFARequired {
			auditActor(c, res.User, "mfa required")
			return api.OK(c, fiber.Map{"mfa_required": true, "mfa_token": res.MFAToken, "mfa_methods": res.MFAMethods})
		}
		auditActor(c, res.User, "")
		setSessionCookie(c, res.SessionToken, auth.SessionTTL)
		return api.OK(c, res.User)
	}
}

type login2faReq struct {
	MFAToken     string `json:"mfa_token" validate:"required,max=128"`
	Code         string `json:"code" validate:"max=16"`
	RecoveryCode string `json:"recovery_code" validate:"max=64"`
}

func login2fa(a *auth.Service) fiber.Handler {
	return func(c fiber.Ctx) error {
		in, err := api.Bind[login2faReq](c)
		if err != nil {
			return err
		}
		if (in.Code == "") == (in.RecoveryCode == "") {
			return api.FieldErr("code", "send either code or recovery_code")
		}
		tok, u, err := a.CompleteMFA(in.MFAToken, c.IP(), in.Code, in.RecoveryCode)
		if err != nil {
			return loginErr(c, nil, err)
		}
		auditActor(c, u, "")
		setSessionCookie(c, tok, auth.SessionTTL)
		return api.OK(c, u)
	}
}

func webauthnRP(c fiber.Ctx) (rpID, origin string) {
	host := c.Host()
	rpID = host
	if h, _, err := net.SplitHostPort(host); err == nil {
		rpID = h
	} else {
		rpID = strings.Trim(host, "[]")
	}
	proto := c.Scheme()
	if proto == "" {
		proto = "http"
	}
	if strings.EqualFold(c.Get("X-Forwarded-Proto"), "https") {
		proto = "https"
	}
	origin = proto + "://" + host
	return rpID, origin
}

type passkeyLoginBeginReq struct {
	MFAToken string `json:"mfa_token" validate:"required,max=128"`
}

type passkeyLoginFinishReq struct {
	MFAToken       string          `json:"mfa_token" validate:"required,max=128"`
	ChallengeToken string          `json:"challenge_token" validate:"required,max=128"`
	Credential     json.RawMessage `json:"credential" validate:"required"`
}

func loginPasskeyBegin(a *auth.Service) fiber.Handler {
	return func(c fiber.Ctx) error {
		in, err := api.Bind[passkeyLoginBeginReq](c)
		if err != nil {
			return err
		}
		rpID, _ := webauthnRP(c)
		opts, ctok, err := a.BeginPasskeyLogin(in.MFAToken, rpID)
		switch {
		case errors.Is(err, auth.ErrInvalidMFAToken):
			return api.Err(fiber.StatusUnauthorized, "invalid_mfa_token", "the login expired, sign in again")
		case errors.Is(err, auth.ErrNotFound):
			return api.Err(fiber.StatusNotFound, "not_found", "no passkeys registered")
		case err != nil:
			return err
		}
		return api.OK(c, fiber.Map{"options": opts, "challenge_token": ctok})
	}
}

func loginPasskeyFinish(a *auth.Service) fiber.Handler {
	return func(c fiber.Ctx) error {
		in, err := api.Bind[passkeyLoginFinishReq](c)
		if err != nil {
			return err
		}
		rpID, origin := webauthnRP(c)
		tok, u, err := a.FinishPasskeyLogin(in.MFAToken, in.ChallengeToken, c.IP(), rpID, origin, in.Credential)
		if err != nil {
			return loginErr(c, nil, err)
		}
		auditActor(c, u, "")
		setSessionCookie(c, tok, auth.SessionTTL)
		return api.OK(c, u)
	}
}

func logout(a *auth.Service) fiber.Handler {
	return func(c fiber.Ctx) error {
		if err := a.Logout(c.Cookies(cookieName)); err != nil {
			return err
		}
		setSessionCookie(c, "", -time.Second)
		return api.OK(c, fiber.Map{})
	}
}

func me(c fiber.Ctx) error { return api.OK(c, c.Locals(userKey).(*auth.User)) }

func changePassword(a *auth.Service) fiber.Handler {
	return func(c fiber.Ctx) error {
		in, err := api.Bind[passwordReq](c)
		if err != nil {
			return err
		}
		err = a.ChangePassword(c.Locals(userKey).(*auth.User).ID, c.Cookies(cookieName), in.Current, in.New)
		if errors.Is(err, auth.ErrInvalidCredentials) {
			return &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed",
				Fields: []api.FieldError{{Field: "current", Message: "is incorrect"}}}
		} else if err != nil {
			return err
		}
		return api.OK(c, fiber.Map{})
	}
}

func changeUsername(a *auth.Service) fiber.Handler {
	return func(c fiber.Ctx) error {
		in, err := api.Bind[usernameReq](c)
		if err != nil {
			return err
		}
		name := strings.TrimSpace(in.Username)
		if err := usernameErr(name); err != nil {
			return err
		}
		err = a.ChangeUsername(c.Locals(userKey).(*auth.User).ID, in.Current, name)
		switch {
		case errors.Is(err, auth.ErrInvalidCredentials):
			return &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed",
				Fields: []api.FieldError{{Field: "current", Message: "is incorrect"}}}
		case errors.Is(err, auth.ErrUsernameTaken):
			return &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed",
				Fields: []api.FieldError{{Field: "username", Message: "is already taken"}}}
		case err != nil:
			return err
		}
		return api.OK(c, fiber.Map{"username": name})
	}
}
