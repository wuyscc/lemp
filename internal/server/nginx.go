package server

import (
	"context"
	"errors"
	"slices"
	"time"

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

// SiteSnippetInfo is a catalogue entry as seen from one site.
type SiteSnippetInfo struct {
	helper.NginxSnippetInfo
	Enabled bool              `json:"enabled"`
	Values  map[string]string `json:"values"` // the stored (resolved) variables when enabled
}

// vhostState reads the site vhost's ownership state ("" when there is none).
func (n *nginxCfg) vhostState(ctx context.Context, domain string) (string, error) {
	var out helper.NginxFileReadResult
	err := n.h.Call(ctx, helper.ActionNginxFileRead, helper.NginxFileArgs{Name: domain + ".conf"}, &out)
	var he *helper.Error
	switch {
	case errors.As(err, &he) && he.Code == helper.CodeNotFound:
		return "", nil
	case err != nil:
		return "", nginxErr(err)
	}
	return out.State, nil
}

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
	var cat helper.NginxSnippetListResult
	if err := n.h.Call(ctx, helper.ActionNginxSnippetList, helper.NginxSnippetListArgs{Domain: st.Domain}, &cat); err != nil {
		return nginxErr(err)
	}
	state, err := n.vhostState(ctx, st.Domain)
	if err != nil {
		return err
	}
	out := make([]SiteSnippetInfo, 0, len(cat.Snippets))
	for _, sn := range cat.Snippets {
		info := SiteSnippetInfo{NginxSnippetInfo: sn, Values: map[string]string{}}
		if i := slices.IndexFunc(st.Snippets, func(x SiteSnippet) bool { return x.Name == sn.Name }); i >= 0 {
			info.Enabled, info.Values = true, st.Snippets[i].Vars
		}
		out = append(out, info)
	}
	return api.OK(c, fiber.Map{"snippets": out, "vhost_state": state, "warning": vhostWarning(st, state)})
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

// saveSnippets persists the site's enabled list.
func (n *nginxCfg) saveSnippets(st *Site, list []SiteSnippet) error {
	return n.sites.setSnippets(st.ID, list)
}

// rerender writes the site's vhost with the given snippet list. It is a
// no-op (false) when the vhost is not the panel's to re-render.
func (n *nginxCfg) rerender(ctx context.Context, st *Site, list []SiteSnippet, state string) (bool, error) {
	if st.Status != "active" || vhostWarning(st, state) != "" {
		return false, nil
	}
	cp := *st
	cp.Snippets, cp.resetEdited = list, false
	if err := n.h.Call(ctx, helper.ActionNginxWriteVhost, vhostArgs(&cp, cp.PHPVersion, false), nil); err != nil {
		return false, err
	}
	return true, nil
}

// enable turns a snippet on (or changes its variables). Order: render the
// snippet files, store the row with the resolved variables, then re-render the
// vhost; if that fails the row and the snippet files are put back.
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
	state, err := n.vhostState(ctx, st.Domain)
	if err != nil {
		return err
	}
	prev := st.Snippets
	prevIdx := slices.IndexFunc(prev, func(x SiteSnippet) bool { return x.Name == name })
	// undoFiles puts the snippet files back to the state before this request.
	undoFiles := helperCall(ctx, n.h, helper.ActionNginxSnippetRemove, helper.NginxSnippetArgs{Domain: st.Domain, Name: name, Reset: true})
	if prevIdx >= 0 {
		undoFiles = helperCall(ctx, n.h, helper.ActionNginxSnippetApply,
			helper.NginxSnippetArgs{Domain: st.Domain, Name: name, Vars: prev[prevIdx].Vars, Reset: true})
	}
	var res helper.NginxSnippetResult
	var list []SiteSnippet
	var rendered bool
	if _, err := runSteps([]step{
		{name: "apply snippet files", undo: undoFiles, do: func() error {
			if err := n.h.Call(ctx, helper.ActionNginxSnippetApply,
				helper.NginxSnippetArgs{Domain: st.Domain, Name: name, Vars: in.Vars, Reset: in.Reset}, &res); err != nil {
				return nginxErr(err)
			}
			list = slices.Clone(prev)
			entry := SiteSnippet{Name: name, Vars: res.Vars}
			if prevIdx >= 0 {
				list[prevIdx] = entry
			} else {
				list = append(list, entry)
			}
			return nil
		}},
		{name: "store snippet row", do: func() error { return n.saveSnippets(st, list) },
			undo: func() error { return n.saveSnippets(st, prev) }},
		{name: "re-render vhost", do: func() (err error) {
			if rendered, err = n.rerender(ctx, st, list, state); err != nil {
				return nginxErr(err)
			}
			return nil
		}},
	}); err != nil {
		return err
	}
	return n.siteResult(c, st, name, res, state, rendered)
}

func (n *nginxCfg) siteResult(c fiber.Ctx, st *Site, name string, res helper.NginxSnippetResult, state string, rendered bool) error {
	return api.OK(c, fiber.Map{"name": name, "files": res.Files, "vars": res.Vars, "output": res.Output,
		"vhost_rendered": rendered, "warning": vhostWarning(st, state)})
}

// disable turns a snippet off. Order: re-render the vhost without it, store the
// row, then remove the files; if that fails the vhost and row are put back.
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
	prev := st.Snippets
	i := slices.IndexFunc(prev, func(x SiteSnippet) bool { return x.Name == name })
	if i < 0 {
		return api.Err(fiber.StatusNotFound, "not_found", "this snippet is not enabled for the site")
	}
	list := slices.Delete(slices.Clone(prev), i, i+1)
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	state, err := n.vhostState(ctx, st.Domain)
	if err != nil {
		return err
	}
	var rendered bool
	restoreVhost := func() error {
		if !rendered {
			return nil
		}
		_, err := n.rerender(ctx, st, prev, state)
		return err
	}
	if _, err := runSteps([]step{
		{name: "re-render vhost", undo: restoreVhost, do: func() (err error) {
			if rendered, err = n.rerender(ctx, st, list, state); err != nil {
				return nginxErr(err)
			}
			return nil
		}},
		{name: "store snippet row", do: func() error { return n.saveSnippets(st, list) },
			undo: func() error { return n.saveSnippets(st, prev) }},
		{name: "remove snippet files", do: helperDo(ctx, n.h, nginxErr, helper.ActionNginxSnippetRemove,
			helper.NginxSnippetArgs{Domain: st.Domain, Name: name, Reset: c.Query("reset") == "true"})},
	}); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{"name": name, "vhost_rendered": rendered, "warning": vhostWarning(st, state)})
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
	return api.OK(c, fiber.Map{"warning": ""})
}

// setSnippets stores a site's enabled snippets (the helper files are the
// caller's business).
func (s *sites) setSnippets(id int64, list []SiteSnippet) error {
	return s.storeSnippets(id, list, time.Now())
}
