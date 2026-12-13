package server

import (
	"context"
	"errors"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

// remoteAccess is the database server's Remote access state in GET
// /db-server: Enabled is the panel's switch (its option file says remote);
// BindAddress, Port and ListeningPublic are what the running server reports.
// An existing host whose server listens on every interface without the
// panel's file shows Enabled false and ListeningPublic true: nothing is
// changed on update, the page warns instead.
type remoteAccess struct {
	Enabled         bool                `json:"enabled"`
	BindAddress     string              `json:"bind_address"`
	Port            int                 `json:"port"`
	ListeningPublic bool                `json:"listening_public"`
	Setting         string              `json:"setting"`          // unset | local | remote | custom
	ServerReachable bool                `json:"server_reachable"` // false: the server could not be asked
	XPlugin         bool                `json:"x_plugin"`         // MySQL X Protocol listening (port XPort)
	XPort           int                 `json:"x_port,omitempty"`
	File            string              `json:"file"`
	Firewall        *rpc.DBFirewallHint `json:"firewall"` // null: could not be checked
}

func remoteAccessOf(info rpc.DBNetworkInfo) *remoteAccess {
	r := &remoteAccess{Enabled: info.Setting == "remote", Setting: info.Setting, File: info.File, Firewall: info.Firewall}
	if l := info.Live; l != nil {
		r.ServerReachable = true
		r.BindAddress, r.Port, r.ListeningPublic = l.BindAddress, l.Port, l.Public
		r.XPlugin, r.XPort = l.XPlugin, l.XPort
	}
	return r
}

// remoteAccess reads the state for GET /db-server; nil when there is no
// database server or the helper cannot say (the rest of the reply stands).
func (d *dbs) remoteAccess() *remoteAccess {
	h := d.registry.h
	if h == nil || d.registry.engine() == "" {
		return nil
	}
	info, err := callHelper(toolHelperTimeout, nil, h.DBNetwork)
	if err != nil {
		return nil
	}
	return remoteAccessOf(info)
}

type remoteAccessReq struct {
	Enabled *bool `json:"enabled" validate:"required"`
}

// setRemoteAccess turns Remote access on or off and restarts the database
// server. Session only and admin only: it changes who can reach the server.
// The firewall is never opened here, and database users still need a host
// other than localhost to log in from elsewhere.
func (d *dbs) setRemoteAccess(c fiber.Ctx) error {
	in, err := api.Bind[remoteAccessReq](c)
	if err != nil {
		return err
	}
	if err := d.registry.needEngine(); err != nil {
		return err
	}
	h := d.registry.h
	if h == nil {
		return api.Err(fiber.StatusBadGateway, "helper_unavailable", "the privileged helper is unavailable")
	}
	on := *in.Enabled
	info, err := callHelper(helperTimeout, remoteAccessErr, func(ctx context.Context) (rpc.DBNetworkInfo, error) {
		return h.SetDBNetwork(ctx, on)
	})
	if err != nil {
		return err
	}
	if on {
		auditOf(c).note("remote access on")
	} else {
		auditOf(c).note("remote access off")
	}
	return api.OK(c, remoteAccessOf(info))
}

func remoteAccessErr(err error) error {
	var he *rpc.Error
	if errors.As(err, &he) {
		switch he.Code {
		case rpc.CodeDBNetworkNotTaken:
			return api.Err(fiber.StatusBadGateway, he.Code, "the database server did not take the setting; the previous setting was restored")
		case rpc.CodeDBNetworkEdited:
			return api.Err(fiber.StatusConflict, he.Code, "the database network option file was edited by hand; the panel leaves it alone")
		}
	}
	return helperErr(err)
}
