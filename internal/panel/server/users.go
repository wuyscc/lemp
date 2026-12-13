package server

import (
	"errors"
	"strings"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/auth"
)

// Panel user management. Every route is session-only and admin-only.
type users struct{ a *auth.Service }

type createUserReq struct {
	Username string `json:"username" validate:"required,min=2,max=64"`
	// Empty generates a password, returned once.
	Password string    `json:"password" validate:"omitempty,min=12,max=256"`
	Role     auth.Role `json:"role" validate:"required,oneof=admin operator viewer"`
}

type updateUserReq struct {
	Role     *auth.Role `json:"role" validate:"omitempty,oneof=admin operator viewer"`
	Disabled *bool      `json:"disabled"`
}

type resetPasswordReq struct {
	// Empty generates a password, returned once.
	Password string `json:"password" validate:"omitempty,min=12,max=256"`
}

type createdUser struct {
	*auth.ManagedUser
	Password string `json:"password,omitempty"` // only when generated, shown once
}

// usernameErr checks a login name: 2 to 64 letters, digits, '.', '_' or '-'.
func usernameErr(name string) error {
	for i := 0; i < len(name); i++ {
		b := name[i]
		if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '.' || b == '_' || b == '-') {
			return api.FieldErr("username", "use letters, digits, ., _, or -")
		}
	}
	if len(name) < 2 {
		return api.FieldErr("username", "must be at least 2 characters")
	}
	return nil
}

// userErr maps user management errors to API errors.
func userErr(err error) error {
	switch {
	case errors.Is(err, auth.ErrNotFound):
		return api.Err(fiber.StatusNotFound, "not_found", "user not found")
	case errors.Is(err, auth.ErrLastAdmin):
		return api.Err(fiber.StatusConflict, "last_admin", "the panel needs at least one enabled admin")
	case errors.Is(err, auth.ErrOwnAccount):
		return api.Err(fiber.StatusConflict, "own_account", "you cannot do this to your own account")
	case errors.Is(err, auth.ErrUsernameTaken):
		return api.FieldErr("username", "is already taken")
	case errors.Is(err, auth.ErrInvalidRole):
		return api.FieldErr("role", "must be admin, operator or viewer")
	}
	return err
}

func (h *users) list(c fiber.Ctx) error {
	l, err := h.a.ListUsers()
	if err != nil {
		return err
	}
	return api.OK(c, l)
}

func (h *users) create(c fiber.Ctx) error {
	in, err := api.Bind[createUserReq](c)
	if err != nil {
		return err
	}
	name := strings.TrimSpace(in.Username)
	if err := usernameErr(name); err != nil {
		return err
	}
	u, generated, err := h.a.CreateUser(name, in.Password, in.Role)
	if err != nil {
		return userErr(err)
	}
	auditOf(c).note("user %d (%s)", auditID(u.ID), allowlisted(u.Role))
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: createdUser{u, generated}})
}

func (h *users) update(c fiber.Ctx) error {
	id, err := idParam(c, "user")
	if err != nil {
		return err
	}
	in, err := api.Bind[updateUserReq](c)
	if err != nil {
		return err
	}
	if in.Role == nil && in.Disabled == nil {
		return api.FieldErr("role", "send role or disabled")
	}
	if in.Role != nil {
		if err := h.a.SetRole(id, *in.Role); err != nil {
			return userErr(err)
		}
	}
	if in.Disabled != nil {
		if err := h.a.SetDisabled(c.Context(), actingUser(c).ID, id, *in.Disabled); err != nil {
			return userErr(err)
		}
	}
	// Only the role SetRole accepted is formatted in; the rest is fixed words.
	e, uid := auditOf(c), auditID(id)
	switch {
	case in.Disabled == nil:
		e.note("user %d: role %s", uid, allowlisted(string(*in.Role)))
	case in.Role == nil && *in.Disabled:
		e.note("user %d: disabled", uid)
	case in.Role == nil:
		e.note("user %d: enabled", uid)
	case *in.Disabled:
		e.note("user %d: role %s, disabled", uid, allowlisted(string(*in.Role)))
	default:
		e.note("user %d: role %s, enabled", uid, allowlisted(string(*in.Role)))
	}
	u, err := h.a.User(id)
	if err != nil {
		return userErr(err)
	}
	return api.OK(c, u)
}

func (h *users) remove(c fiber.Ctx) error {
	id, err := idParam(c, "user")
	if err != nil {
		return err
	}
	if err := h.a.DeleteUser(actingUser(c).ID, id); err != nil {
		return userErr(err)
	}
	auditOf(c).note("user %d", auditID(id))
	return api.OK(c, fiber.Map{})
}

func (h *users) resetPassword(c fiber.Ctx) error {
	id, err := idParam(c, "user")
	if err != nil {
		return err
	}
	in, err := api.Bind[resetPasswordReq](c)
	if err != nil {
		return err
	}
	generated, err := h.a.ResetUserPassword(c.Context(), actingUser(c).ID, id, in.Password)
	if err != nil {
		return userErr(err)
	}
	auditOf(c).note("user %d", auditID(id))
	out := fiber.Map{}
	if generated != "" {
		out["password"] = generated // shown once
	}
	return api.OK(c, out)
}
