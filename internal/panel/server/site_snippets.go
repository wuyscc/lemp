package server

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/stack/nginx/snippets"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/txplan"
)

// Vhost warnings returned with snippet changes: the vhost is not re-rendered,
// so a new include is not added (or a removed one not dropped).
const (
	warnUserEdited = "vhost_user_edited" // the vhost file was edited by hand
	warnImported   = "vhost_imported"    // the installer's vhost, not yet managed by the panel
)

// drift is how the row and the files of one snippet disagree.
type drift string

const (
	driftNone drift = ""
	// The row says enabled, but the file is missing or lost its header (was
	// edited by hand); the helper's Applied cannot tell the two apart.
	driftRowWithoutFile drift = "row_without_file"
	// A snippet file the panel wrote is on disk, but no row enables it.
	driftFileWithoutRow drift = "file_without_row"
)

// driftText is the message the UI shows for a drift.
var driftText = map[drift]string{
	driftRowWithoutFile: "The panel has this snippet enabled, but its file is missing or was edited by hand. If the file is missing, save its settings to write it again. If it was edited by hand, saving and disabling are refused until the edits are undone; review or restore the file in the nginx editor.",
	driftFileWithoutRow: "A file of this snippet is on disk, but the panel does not have the snippet enabled. Enable it to take the file over, or disable it to remove the file.",
}

// warningText is the message the UI shows for a vhost warning (vhostWarning).
var warningText = map[string]string{
	warnUserEdited: "This site's nginx config was edited by hand, so the panel does not re-render it. Enabling or disabling a snippet does not add or remove its include; add or remove the include line in the file yourself, or reset the config to the template.",
	warnImported:   "This site's nginx config is the installer's and the panel does not re-render it until the site is saved. Enabling a snippet does not add its include yet.",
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

// reconcile compares the two sources of one snippet.
func reconcile(row, applied bool) drift {
	switch {
	case row && !applied:
		return driftRowWithoutFile
	case !row && applied:
		return driftFileWithoutRow
	}
	return driftNone
}

// SiteSnippetInfo is a catalogue entry as seen from one site: Enabled is the
// row, Applied the files, Drift where they disagree.
type SiteSnippetInfo struct {
	rpc.NginxSnippetInfo
	Enabled      bool              `json:"enabled"`
	Values       map[string]string `json:"values"` // the stored (resolved) variables when enabled
	Drift        drift             `json:"drift"`
	DriftMessage string            `json:"drift_message"`
}

// siteSnippetList is GET /sites/:id/snippets.
type siteSnippetList struct {
	Snippets       []SiteSnippetInfo `json:"snippets"`
	VhostState     string            `json:"vhost_state"`
	Warning        string            `json:"warning"`
	WarningMessage string            `json:"warning_message"`
}

// snippetEnableResult is PUT /sites/:id/snippets/:name.
type snippetEnableResult struct {
	Name string `json:"name"`
	rpc.NginxSnippetResult
	VhostRendered  bool   `json:"vhost_rendered"`
	Warning        string `json:"warning"`
	WarningMessage string `json:"warning_message"`
}

// snippetDisableResult is DELETE /sites/:id/snippets/:name.
type snippetDisableResult struct {
	Name           string `json:"name"`
	VhostRendered  bool   `json:"vhost_rendered"`
	Warning        string `json:"warning"`
	WarningMessage string `json:"warning_message"`
}

type siteSnippetReq struct {
	Vars  map[string]string `json:"vars" validate:"max=40,dive,keys,max=64,endkeys,max=512"`
	Reset bool              `json:"reset"` // take over a snippet file that was edited by hand
}

// siteSnippetName validates the :name route parameter against the catalogue.
func siteSnippetName(c fiber.Ctx) (string, error) {
	name := c.Params("name")
	if _, ok := snippets.Lookup(name); !ok {
		return "", api.Err(fiber.StatusNotFound, "not_found", "no such snippet")
	}
	return name, nil
}

// snippetCatalogue reads the catalogue with the files' state for domain.
func (s *sites) snippetCatalogue(ctx context.Context, domain string) ([]rpc.NginxSnippetInfo, error) {
	cat, err := s.h.NginxSnippetList(ctx, domain)
	if err != nil {
		return nil, nginxErr(err)
	}
	return cat.Snippets, nil
}

// listSnippets reads both sources for every catalogue entry of siteID and reconciles them.
func (s *sites) listSnippets(c fiber.Ctx) error {
	st, err := s.records.find(actingUser(c), c.Params("id"))
	if err != nil {
		return err
	}
	ctx, cancel := ctxHelper()
	defer cancel()
	cat, err := s.snippetCatalogue(ctx, st.Domain)
	if err != nil {
		return err
	}
	state, err := s.vhostState(ctx, st.Domain)
	if err != nil {
		return err
	}
	w := vhostWarning(st, state)
	out := &siteSnippetList{Snippets: make([]SiteSnippetInfo, 0, len(cat)), VhostState: state, Warning: w, WarningMessage: warningText[w]}
	for _, sn := range cat {
		info := SiteSnippetInfo{NginxSnippetInfo: sn, Values: map[string]string{}}
		if i := rowIndex(st.Snippets, sn.Name); i >= 0 {
			info.Enabled, info.Values = true, st.Snippets[i].Vars
		}
		info.Drift = reconcile(info.Enabled, sn.Applied)
		info.DriftMessage = driftText[info.Drift]
		out.Snippets = append(out.Snippets, info)
	}
	return api.OK(c, out)
}

// previewSnippet renders a snippet for siteID without writing files.
func (s *sites) previewSnippet(c fiber.Ctx) error {
	name, err := siteSnippetName(c)
	if err != nil {
		return err
	}
	in, err := api.Bind[siteSnippetReq](c)
	if err != nil {
		return err
	}
	st, err := s.records.find(actingUser(c), c.Params("id"))
	if err != nil {
		return err
	}
	ctx, cancel := ctxHelper()
	defer cancel()
	out, err := s.h.NginxSnippetPreview(ctx, rpc.NginxSnippetArgs{Domain: st.Domain, Name: name, Vars: in.Vars})
	if err != nil {
		return nginxErr(err)
	}
	return api.OK(c, &out)
}

func rowIndex(list []SiteSnippet, name string) int {
	return slices.IndexFunc(list, func(x SiteSnippet) bool { return x.Name == name })
}

// vhostState reads the site vhost's ownership state ("" when there is none).
func (s *sites) vhostState(ctx context.Context, domain string) (string, error) {
	out, err := s.h.NginxFileRead(ctx, domain+".conf")
	var he *rpc.Error
	switch {
	case errors.As(err, &he) && he.Code == rpc.CodeNotFound:
		return "", nil
	case err != nil:
		return "", nginxErr(err)
	}
	return out.State, nil
}

// rerender writes the site's vhost with the given snippet list. It is a
// no-op (false) when the vhost is not the panel's to re-render.
func (s *sites) rerender(ctx context.Context, st *Site, list []SiteSnippet, state string) (bool, error) {
	if st.Status != "active" || vhostWarning(st, state) != "" {
		return false, nil
	}
	cp := *st
	cp.Snippets, cp.resetEdited = list, false
	if err := s.h.WriteVhost(ctx, vhostArgs(&cp, cp.PHPVersion, false)); err != nil {
		return false, err
	}
	return true, nil
}

// enableSnippet turns a snippet on (or changes its variables). Order: write the
// snippet files, store the row with the resolved variables, re-render the
// vhost; a failure undoes the earlier steps in reverse.
func (s *sites) enableSnippet(c fiber.Ctx) error {
	name, err := siteSnippetName(c)
	if err != nil {
		return err
	}
	in, err := api.Bind[siteSnippetReq](c)
	if err != nil {
		return err
	}
	out, err := mutateSites(s.records, func(ctx context.Context) (*snippetEnableResult, error) {
		st, err := s.records.find(actingUser(c), c.Params("id"))
		if err != nil {
			return nil, err
		}
		state, err := s.vhostState(ctx, st.Domain)
		if err != nil {
			return nil, err
		}
		prev := st.Snippets
		prevIdx := rowIndex(prev, name)
		// undoFiles puts the snippet files back to the state before this request.
		undoFiles := func(ctx context.Context) error {
			return s.h.NginxSnippetRemove(ctx, rpc.NginxSnippetArgs{Domain: st.Domain, Name: name, Reset: true})
		}
		if prevIdx >= 0 {
			prevVars := prev[prevIdx].Vars
			undoFiles = func(ctx context.Context) error {
				_, err := s.h.NginxSnippetApply(ctx, rpc.NginxSnippetArgs{Domain: st.Domain, Name: name, Vars: prevVars, Reset: true})
				return err
			}
		}
		w := vhostWarning(st, state)
		var res rpc.NginxSnippetResult
		var rendered bool
		var list []SiteSnippet
		label := stepLabel(st.Domain, name)
		plan := txplan.NewPlan(ctx, nginxErr, unfinishedNote)
		plan.Do(label("apply files"), func() (err error) {
			if res, err = s.h.NginxSnippetApply(ctx, rpc.NginxSnippetArgs{Domain: st.Domain, Name: name, Vars: in.Vars, Reset: in.Reset}); err != nil {
				return nginxErr(err)
			}
			return nil
		}, undoFiles)
		plan.Do(label("store row"), func() error {
			list = slices.Clone(prev)
			entry := SiteSnippet{Name: name, Vars: res.Vars}
			if prevIdx >= 0 {
				list[prevIdx] = entry
			} else {
				list = append(list, entry)
			}
			return s.records.setSnippets(st.ID, list)
		}, func(context.Context) error { return s.records.setSnippets(st.ID, prev) })
		plan.Do(label("re-render vhost"), func() (err error) {
			if rendered, err = s.rerender(ctx, st, list, state); err != nil {
				return nginxErr(err)
			}
			return nil
		}, nil)
		if err := plan.Run(); err != nil {
			return nil, err
		}
		return &snippetEnableResult{
			Name:               name,
			NginxSnippetResult: res,
			VhostRendered:      rendered,
			Warning:            w,
			WarningMessage:     warningText[w],
		}, nil
	})
	if err != nil {
		return err
	}
	return api.OK(c, out)
}

// disableSnippet turns a snippet off. Order: re-render the vhost without it,
// store the row, remove the files; a failure undoes the earlier steps in
// reverse. A snippet with no row but its file on disk (driftFileWithoutRow)
// only has its file removed; with neither it is not found.
func (s *sites) disableSnippet(c fiber.Ctx) error {
	name, err := siteSnippetName(c)
	if err != nil {
		return err
	}
	reset := c.Query("reset") == "true"
	out, err := mutateSites(s.records, func(ctx context.Context) (*snippetDisableResult, error) {
		st, err := s.records.find(actingUser(c), c.Params("id"))
		if err != nil {
			return nil, err
		}
		prev := st.Snippets
		i := rowIndex(prev, name)
		state, err := s.vhostState(ctx, st.Domain)
		if err != nil {
			return nil, err
		}
		w := vhostWarning(st, state)
		label := stepLabel(st.Domain, name)
		removeArgs := rpc.NginxSnippetArgs{Domain: st.Domain, Name: name, Reset: reset}
		if i < 0 {
			cat, err := s.snippetCatalogue(ctx, st.Domain)
			if err != nil {
				return nil, err
			}
			if j := slices.IndexFunc(cat, func(x rpc.NginxSnippetInfo) bool { return x.Name == name }); j < 0 || !cat[j].Applied {
				return nil, api.Err(fiber.StatusNotFound, "not_found", "this snippet is not enabled for the site")
			}
			if err := s.h.NginxSnippetRemove(ctx, removeArgs); err != nil {
				return nil, nginxErr(err)
			}
			return &snippetDisableResult{Name: name, Warning: w, WarningMessage: warningText[w]}, nil
		}
		list := slices.Delete(slices.Clone(prev), i, i+1)
		var rendered bool
		restoreVhost := func(ctx context.Context) error {
			if !rendered {
				return nil
			}
			_, err := s.rerender(ctx, st, prev, state)
			return err
		}
		plan := txplan.NewPlan(ctx, nginxErr, unfinishedNote)
		plan.Do(label("re-render vhost"), func() (err error) {
			if rendered, err = s.rerender(ctx, st, list, state); err != nil {
				return nginxErr(err)
			}
			return nil
		}, restoreVhost)
		plan.Do(label("store row"), func() error { return s.records.setSnippets(st.ID, list) },
			func(context.Context) error { return s.records.setSnippets(st.ID, prev) })
		plan.Call(label("remove files"), func(ctx context.Context) error { return s.h.NginxSnippetRemove(ctx, removeArgs) }, nil)
		if err := plan.Run(); err != nil {
			return nil, err
		}
		return &snippetDisableResult{
			Name:           name,
			VhostRendered:  rendered,
			Warning:        w,
			WarningMessage: warningText[w],
		}, nil
	})
	if err != nil {
		return err
	}
	return api.OK(c, out)
}

// resetVhost renders the site's vhost from the template again, discarding hand
// edits (the "reset to template" action).
func (s *sites) resetVhost(c fiber.Ctx) error {
	err := s.records.mutate(func(ctx context.Context) error {
		st, err := s.records.find(actingUser(c), c.Params("id"))
		if err != nil {
			return err
		}
		if st.Imported {
			return api.Err(fiber.StatusConflict, "site_imported", "save the site first: the installer's vhost is not managed by the panel yet")
		}
		if st.Status != "active" {
			return api.Err(fiber.StatusConflict, "site_disabled", "the site is disabled and has no vhost")
		}
		cp := *st
		cp.resetEdited = true
		if err := s.h.WriteVhost(ctx, vhostArgs(&cp, cp.PHPVersion, false)); err != nil {
			return nginxErr(err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return api.OK(c, fiber.Map{"warning": "", "warning_message": ""})
}

// stepLabel names a step for runSteps' log line: which snippet of which site.
func stepLabel(domain, name string) func(string) string {
	return func(what string) string { return fmt.Sprintf("nginx snippet %s of %s: %s", name, domain, what) }
}
