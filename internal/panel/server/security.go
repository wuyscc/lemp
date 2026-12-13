package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/url"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/fail2ban"
	"meow/internal/core/secrets"
	"meow/internal/panel/api"
	"meow/internal/panel/auth"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/totp"
)

// totpIssuer is the label authenticator apps show.
const totpIssuer = "meow-panel"

type security struct {
	a   *auth.Service
	h   *rpc.Client
	now func() time.Time
}

func me2(c fiber.Ctx) *auth.User { return c.Locals(userKey).(*auth.User) }

// secondFactorErr maps auth errors of password/code checks to API errors.
func secondFactorErr(err error) error {
	switch {
	case errors.Is(err, auth.ErrInvalidCode):
		return api.FieldErr("code", "is incorrect")
	case errors.Is(err, auth.ErrInvalidCredentials):
		return api.FieldErr("password", "is incorrect")
	case errors.Is(err, auth.ErrLocked):
		return api.Err(fiber.StatusTooManyRequests, "locked", "too many failed attempts, try again later")
	case errors.Is(err, auth.ErrNotEnabled):
		return api.Err(fiber.StatusConflict, "not_enabled", "2FA is not enabled")
	case errors.Is(err, secrets.ErrNoKey):
		return api.Err(fiber.StatusServiceUnavailable, "encryption_unavailable", "the panel has no encryption key configured")
	}
	return err
}

type codeReq struct {
	Code string `json:"code" validate:"required,max=64"`
}

type disable2faReq struct {
	Password string `json:"password" validate:"required,max=256"`
	Code     string `json:"code" validate:"required,max=64"`
}

func (s *security) status(c fiber.Ctx) error {
	st, err := s.a.TOTPStatus(me2(c).ID)
	if err != nil {
		return err
	}
	return api.OK(c, st)
}

func (s *security) setup(c fiber.Ctx) error {
	secret, username, err := s.a.SetupTOTP(me2(c).ID)
	if errors.Is(err, auth.ErrConflict) {
		return api.Err(fiber.StatusConflict, "already_enabled", "2FA is already enabled")
	} else if err != nil {
		return secondFactorErr(err)
	}
	return api.OK(c, fiber.Map{"secret": totp.EncodeSecret(secret), "uri": totp.URI(totpIssuer, username, secret)})
}

func (s *security) enable(c fiber.Ctx) error {
	in, err := api.Bind[codeReq](c)
	if err != nil {
		return err
	}
	rc, err := s.a.EnableTOTP(me2(c).ID, in.Code)
	if err != nil {
		return secondFactorErr(err)
	}
	auditOf(c).note("2FA enabled")
	return api.OK(c, fiber.Map{"recovery_codes": rc})
}

func (s *security) disable(c fiber.Ctx) error {
	in, err := api.Bind[disable2faReq](c)
	if err != nil {
		return err
	}
	if err := s.a.DisableTOTP(me2(c).ID, c.IP(), in.Password, in.Code); err != nil {
		return secondFactorErr(err)
	}
	return api.OK(c, fiber.Map{})
}

func (s *security) regenerate(c fiber.Ctx) error {
	in, err := api.Bind[codeReq](c)
	if err != nil {
		return err
	}
	rc, err := s.a.RegenerateRecovery(me2(c).ID, c.IP(), in.Code)
	if err != nil {
		return secondFactorErr(err)
	}
	return api.OK(c, fiber.Map{"recovery_codes": rc})
}

// ---- passkeys ----

type passkeyRegisterFinishReq struct {
	ChallengeToken string          `json:"challenge_token" validate:"required,max=128"`
	Name           string          `json:"name" validate:"max=64"`
	Credential     json.RawMessage `json:"credential" validate:"required"`
}

func (s *security) listPasskeys(c fiber.Ctx) error {
	l, err := s.a.ListPasskeys(me2(c).ID)
	if err != nil {
		return err
	}
	return api.OK(c, l)
}

func (s *security) beginPasskeyRegister(c fiber.Ctx) error {
	rpID, _ := webauthnRP(c)
	opts, ctok, err := s.a.BeginPasskeyRegistration(me2(c).ID, rpID)
	if err != nil {
		return err
	}
	return api.OK(c, fiber.Map{"options": opts, "challenge_token": ctok})
}

func (s *security) finishPasskeyRegister(c fiber.Ctx) error {
	in, err := api.Bind[passkeyRegisterFinishReq](c)
	if err != nil {
		return err
	}
	rpID, origin := webauthnRP(c)
	info, err := s.a.FinishPasskeyRegistration(me2(c).ID, in.ChallengeToken, in.Name, rpID, origin, in.Credential)
	switch {
	case errors.Is(err, auth.ErrInvalidWebAuthn):
		return api.FieldErr("credential", "invalid passkey credential")
	case errors.Is(err, auth.ErrConflict):
		return api.Err(fiber.StatusConflict, "already_registered", "this passkey is already registered")
	case err != nil:
		return err
	}
	auditOf(c).note("passkey %d", auditID(info.ID))
	return api.OK(c, info)
}

func (s *security) deletePasskey(c fiber.Ctx) error {
	id, err := idParam(c, "passkey")
	if err != nil {
		return err
	}
	if err := s.a.DeletePasskey(me2(c).ID, id); errors.Is(err, auth.ErrNotFound) {
		return api.Err(fiber.StatusNotFound, "not_found", "passkey not found")
	} else if err != nil {
		return err
	}
	auditOf(c).note("passkey %d", auditID(id))
	return api.OK(c, fiber.Map{})
}

// ---- tokens ----

type createTokenReq struct {
	Name          string `json:"name" validate:"required,min=1,max=64"`
	Scope         string `json:"scope" validate:"required,oneof=read write"`
	ExpiresInDays int    `json:"expires_in_days" validate:"min=0,max=365"`
}

type createdToken struct {
	*auth.APIToken
	Token string `json:"token"` // shown once
}

func (s *security) listTokens(c fiber.Ctx) error {
	l, err := s.a.ListTokens(me2(c).ID)
	if err != nil {
		return err
	}
	return api.OK(c, l)
}

func (s *security) createToken(c fiber.Ctx) error {
	in, err := api.Bind[createTokenReq](c)
	if err != nil {
		return err
	}
	var exp *time.Time
	if in.ExpiresInDays > 0 {
		t := s.now().Add(time.Duration(in.ExpiresInDays) * 24 * time.Hour)
		exp = &t
	}
	plain, t, err := s.a.CreateToken(me2(c).ID, in.Name, in.Scope, exp)
	if err != nil {
		return err
	}
	auditOf(c).note("token %d (%s)", auditID(t.ID), allowlisted(t.Scope))
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: createdToken{t, plain}})
}

func (s *security) revokeToken(c fiber.Ctx) error {
	id, err := idParam(c, "token")
	if err != nil {
		return err
	}
	if err := s.a.RevokeToken(me2(c).ID, id); errors.Is(err, auth.ErrNotFound) {
		return api.Err(fiber.StatusNotFound, "not_found", "token not found")
	} else if err != nil {
		return err
	}
	auditOf(c).note("token %d", auditID(id))
	return api.OK(c, fiber.Map{})
}

// ---- sessions ----

func (s *security) listSessions(c fiber.Ctx) error {
	l, err := s.a.Sessions(me2(c).ID, c.Cookies(cookieName))
	if err != nil {
		return err
	}
	return api.OK(c, l)
}

func (s *security) revokeSession(c fiber.Ctx) error {
	id, err := idParam(c, "session")
	if err != nil {
		return err
	}
	if err := s.a.RevokeSession(me2(c).ID, id); errors.Is(err, auth.ErrNotFound) {
		return api.Err(fiber.StatusNotFound, "not_found", "session not found")
	} else if err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}

// ---- login bans ----

func (s *security) listBans(c fiber.Ctx) error {
	l, err := s.a.ListIPBans()
	if err != nil {
		return err
	}
	return api.OK(c, l)
}

func (s *security) unban(c fiber.Ctx) error {
	ip, err := url.PathUnescape(c.Params("ip"))
	if err != nil || net.ParseIP(ip) == nil {
		return api.Err(fiber.StatusNotFound, "not_found", "ban not found")
	}
	if err := s.a.Unban(ip); errors.Is(err, auth.ErrNotFound) {
		return api.Err(fiber.StatusNotFound, "not_found", "ban not found")
	} else if err != nil {
		return err
	}
	auditOf(c).note("unbanned %s", allowlisted(ip)) // net.ParseIP accepted it
	return api.OK(c, fiber.Map{})
}

// ---- read-only host status ----

func (s *security) fail2ban(c fiber.Ctx) error {
	return callSecurityStatus(c, "fail2ban", s.h.SecurityFail2ban)
}

func (s *security) changeFail2ban(ban bool) fiber.Handler {
	return func(c fiber.Ctx) error {
		args, err := api.Bind[struct {
			Jail string `json:"jail" validate:"required"`
			IP   string `json:"ip" validate:"required"`
		}](c)
		if err != nil {
			return err
		}
		addr, err := fail2ban.Validate(args.Jail, args.IP)
		if err != nil {
			return api.Err(fiber.StatusUnprocessableEntity, "invalid_args", err.Error())
		}
		// Only a validated jail and canonical IP enter the audit record.
		auditOf(c).note("%s %s", allowlisted(args.Jail), allowlisted(addr.String()))
		ctx, cancel := context.WithTimeout(c.Context(), helperTimeout)
		defer cancel()
		if err := s.h.ChangeFail2ban(ctx, rpc.Fail2banChangeArgs{Jail: args.Jail, IP: addr.String(), Ban: ban}); err != nil {
			var helper *rpc.Error
			if errors.As(err, &helper) {
				switch helper.Code {
				case rpc.CodeInvalidArgs:
					return api.Err(fiber.StatusUnprocessableEntity, helper.Code, helper.Message)
				case rpc.CodeExecFailed:
					return api.Err(fiber.StatusBadGateway, helper.Code, "Fail2ban could not apply the change. Check the service and jail.")
				}
			}
			return helperErr(err)
		}
		return api.OK(c, fiber.Map{})
	}
}

func (s *security) firewall(c fiber.Ctx) error {
	return callSecurityStatus(c, "firewall", s.h.SecurityFirewall)
}

func callSecurityStatus[T any](c fiber.Ctx, name string, fn func(context.Context) (T, error)) error {
	ctx, cancel := context.WithTimeout(c.Context(), helperTimeout)
	defer cancel()
	res, err := fn(ctx)
	if err != nil {
		log.Printf("security: %s: %v", name, err)
		return api.Err(fiber.StatusBadGateway, "helper_failed", "could not read the status")
	}
	return api.OK(c, res)
}
