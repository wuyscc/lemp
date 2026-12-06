package server

import (
	"context"
	"errors"

	"github.com/gofiber/fiber/v3"

	"meow/internal/api"
	"meow/internal/core/stack/nginx/snippets"
	"meow/internal/helper"
)

func init() {
	api.Register("nginx_name", helper.ValidNginxName, "must be NAME.conf or snippets/NAME.conf (letters, digits, '.', '_' and '-')")
	api.Register("snippet_name", snippets.ValidName, "must be a snippet name from the catalogue")
}

// Vhost warnings returned with snippet changes: the vhost is not re-rendered,
// so a new include is not added (or a removed one not dropped).
const (
	warnUserEdited = "vhost_user_edited" // the vhost file was edited by hand
	warnImported   = "vhost_imported"    // the installer's vhost, not yet managed by the panel
)

// nginxCfg serves the nginx editor (/nginx/*) and the per-site snippets.
type nginxCfg struct {
	sites *sites
	h     Helper
	snip  *snippetState
}

// nginxErr maps helper failures of the editor routes. Unlike helperErr it
// returns nginx's own text for a failed test (the editor shows it) and the
// helper's message for rejected input (validated names and variables only).
func nginxErr(err error) error {
	var he *helper.Error
	if !errors.As(err, &he) {
		return helperErr(err)
	}
	switch he.Code {
	case helper.CodeNginxTestFailed:
		return api.Err(fiber.StatusUnprocessableEntity, "nginx_test_failed", he.Message)
	case helper.CodeInvalidArgs:
		return api.Err(fiber.StatusUnprocessableEntity, "invalid_config", he.Message)
	case helper.CodeTooLarge:
		return api.Err(fiber.StatusRequestEntityTooLarge, "too_large", "the file is over 1 MiB")
	case helper.CodeBinary:
		return api.Err(fiber.StatusUnprocessableEntity, "not_text", "the file is not valid UTF-8 text")
	case helper.CodeNotFound:
		return api.Err(fiber.StatusNotFound, "not_found", "no such nginx file")
	case helper.CodeConflict:
		return api.Err(fiber.StatusConflict, "conflict", he.Message)
	case helper.CodePathEscape:
		return api.Err(fiber.StatusUnprocessableEntity, "helper_rejected", "the file is not a regular file inside the nginx config")
	}
	return helperErr(err)
}

// --- files ---

type nginxFileReq struct {
	Name    string `json:"name" validate:"required,nginx_name"`
	Content string `json:"content" validate:"max=1048576"`
}

func (n *nginxCfg) listFiles(c fiber.Ctx) error {
	ctx, cancel := ctxHelper()
	defer cancel()
	var out helper.NginxFileListResult
	if err := n.h.Call(ctx, helper.ActionNginxFileList, struct{}{}, &out); err != nil {
		return nginxErr(err)
	}
	return api.OK(c, out.Files)
}

func (n *nginxCfg) readFile(c fiber.Ctx) error {
	name := c.Query("name")
	if !helper.ValidNginxName(name) {
		return invalid(api.FieldError{Field: "name", Message: "must be NAME.conf or snippets/NAME.conf"})
	}
	ctx, cancel := ctxHelper()
	defer cancel()
	var out helper.NginxFileReadResult
	if err := n.h.Call(ctx, helper.ActionNginxFileRead, helper.NginxFileArgs{Name: name}, &out); err != nil {
		return nginxErr(err)
	}
	return api.OK(c, out)
}

// testFile stages the candidate content in a copy of the nginx tree; nothing
// is written. A rejected config is 422 nginx_test_failed with nginx's text.
func (n *nginxCfg) testFile(c fiber.Ctx) error {
	in, err := api.Bind[nginxFileReq](c)
	if err != nil {
		return err
	}
	ctx, cancel := ctxHelper()
	defer cancel()
	var out helper.NginxFileTestResult
	if err := n.h.Call(ctx, helper.ActionNginxFileTest, helper.NginxFileSaveArgs{Name: in.Name, Content: in.Content}, &out); err != nil {
		return nginxErr(err)
	}
	return api.OK(c, fiber.Map{"ok": true, "output": out.Output})
}

// saveFile stages, writes, reloads and rolls back on failure (all in the helper).
func (n *nginxCfg) saveFile(c fiber.Ctx) error {
	in, err := api.Bind[nginxFileReq](c)
	if err != nil {
		return err
	}
	n.sites.mu.Lock() // the same lock as site saves: they rewrite the same files
	defer n.sites.mu.Unlock()
	ctx, cancel := ctxHelper()
	defer cancel()
	if err := n.h.Call(ctx, helper.ActionNginxFileSave, helper.NginxFileSaveArgs{Name: in.Name, Content: in.Content}, nil); err != nil {
		return nginxErr(err)
	}
	var out helper.NginxFileReadResult
	if err := n.h.Call(ctx, helper.ActionNginxFileRead, helper.NginxFileArgs{Name: in.Name}, &out); err != nil {
		return nginxErr(err)
	}
	return api.OK(c, out)
}

// --- snippet catalogue ---

type snippetReq struct {
	Domain string            `json:"domain" validate:"required,domain"`
	Name   string            `json:"name" validate:"required,snippet_name"`
	Vars   map[string]string `json:"vars" validate:"max=40,dive,keys,max=64,endkeys,max=512"`
}

type siteSnippetReq struct {
	Vars  map[string]string `json:"vars" validate:"max=40,dive,keys,max=64,endkeys,max=512"`
	Reset bool              `json:"reset"` // take over a snippet file that was edited by hand
}

func (n *nginxCfg) catalogue(c fiber.Ctx) error {
	ctx, cancel := ctxHelper()
	defer cancel()
	var out helper.NginxSnippetListResult
	if err := n.h.Call(ctx, helper.ActionNginxSnippetList, helper.NginxSnippetListArgs{}, &out); err != nil {
		return nginxErr(err)
	}
	return api.OK(c, out.Snippets)
}

func (n *nginxCfg) preview(ctx context.Context, domain, name string, vars map[string]string) (*helper.NginxSnippetResult, error) {
	var out helper.NginxSnippetResult
	if err := n.h.Call(ctx, helper.ActionNginxSnippetPreview, helper.NginxSnippetArgs{Domain: domain, Name: name, Vars: vars}, &out); err != nil {
		return nil, nginxErr(err)
	}
	return &out, nil
}

// previewAny renders a snippet for any domain (the /nginx template picker).
// Nothing is written; nginx's test of the result is part of the answer.
func (n *nginxCfg) previewAny(c fiber.Ctx) error {
	in, err := api.Bind[snippetReq](c)
	if err != nil {
		return err
	}
	if _, ok := snippets.Lookup(in.Name); !ok {
		return invalid(api.FieldError{Field: "name", Message: "is not in the catalogue"})
	}
	ctx, cancel := ctxHelper()
	defer cancel()
	out, err := n.preview(ctx, in.Domain, in.Name, in.Vars)
	if err != nil {
		return err
	}
	return api.OK(c, out)
}

// --- per-site snippets ---

// vhostWarning is why a site's vhost will not be re-rendered ("" = it will).
func vhostWarning(st *Site, state string) string {
	switch {
	case st.Imported:
		return warnImported
	case state == "user-edited":
		return warnUserEdited
	}
	return ""
}

func (n *nginxCfg) siteList(c fiber.Ctx) error {
	st, err := n.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	ctx, cancel := ctxHelper()
	defer cancel()
	out, err := n.snip.list(ctx, st)
	if err != nil {
		return err
	}
	return api.OK(c, out)
}

// siteSnippetName validates the :name route parameter against the catalogue.
func siteSnippetName(c fiber.Ctx) (string, error) {
	name := c.Params("name")
	if _, ok := snippets.Lookup(name); !ok {
		return "", api.Err(fiber.StatusNotFound, "not_found", "no such snippet")
	}
	return name, nil
}

func (n *nginxCfg) sitePreview(c fiber.Ctx) error {
	name, err := siteSnippetName(c)
	if err != nil {
		return err
	}
	in, err := api.Bind[siteSnippetReq](c)
	if err != nil {
		return err
	}
	st, err := n.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	ctx, cancel := ctxHelper()
	defer cancel()
	out, err := n.preview(ctx, st.Domain, name, in.Vars)
	if err != nil {
		return err
	}
	return api.OK(c, out)
}

// enable turns a snippet on or changes its variables (snippetState.enable).
func (n *nginxCfg) enable(c fiber.Ctx) error {
	name, err := siteSnippetName(c)
	if err != nil {
		return err
	}
	in, err := api.Bind[siteSnippetReq](c)
	if err != nil {
		return err
	}
	n.sites.mu.Lock()
	defer n.sites.mu.Unlock()
	st, err := n.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	ch, err := n.snip.enable(ctx, st, name, in.Vars, in.Reset)
	if err != nil {
		return err
	}
	return api.OK(c, fiber.Map{"name": name, "files": ch.res.Files, "vars": ch.res.Vars, "output": ch.res.Output,
		"vhost_rendered": ch.rendered, "warning": ch.warning, "warning_message": warningText[ch.warning]})
}

// disable turns a snippet off (snippetState.disable).
func (n *nginxCfg) disable(c fiber.Ctx) error {
	name, err := siteSnippetName(c)
	if err != nil {
		return err
	}
	n.sites.mu.Lock()
	defer n.sites.mu.Unlock()
	st, err := n.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	ch, err := n.snip.disable(ctx, st, name, c.Query("reset") == "true")
	if err != nil {
		return err
	}
	return api.OK(c, fiber.Map{"name": name, "vhost_rendered": ch.rendered, "warning": ch.warning, "warning_message": warningText[ch.warning]})
}

// resetVhost renders the site's vhost from the template again, discarding
// hand edits (the "reset to template" action).
func (n *nginxCfg) resetVhost(c fiber.Ctx) error {
	n.sites.mu.Lock()
	defer n.sites.mu.Unlock()
	st, err := n.sites.get(c.Params("id"))
	if err != nil {
		return err
	}
	if st.Imported {
		return api.Err(fiber.StatusConflict, "site_imported", "save the site first: the installer's vhost is not managed by the panel yet")
	}
	if st.Status != "active" {
		return api.Err(fiber.StatusConflict, "site_disabled", "the site is disabled and has no vhost")
	}
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	cp := *st
	cp.resetEdited = true
	if err := n.h.Call(ctx, helper.ActionNginxWriteVhost, vhostArgs(&cp, cp.PHPVersion, false), nil); err != nil {
		return nginxErr(err)
	}
	return api.OK(c, fiber.Map{"warning": "", "warning_message": ""})
}
