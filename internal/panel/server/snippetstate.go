package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper"
)

// Vhost warnings returned with snippet changes: the vhost is not re-rendered,
// so a new include is not added (or a removed one not dropped).
const (
	warnUserEdited = "vhost_user_edited" // the vhost file was edited by hand
	warnImported   = "vhost_imported"    // the installer's vhost, not yet managed by the panel
)

// snippetState is the one owner of per-site nginx & snippet state:
// "is this snippet applied on this site" and "is the vhost panel-managed".
// Two sources answer snippet state: the site's store row (sites.snippets: the
// panel's intent and the resolved variables) and the files on disk, which the
// helper reports through nginx.snippet.list (Applied: the server-block file
// exists and still carries the snippet header). enable and disable serialize
// under sites.mu and change both in the orders documented with nginx.snippet.*
// in helper/protocol.go, using stepPlan/runSteps so failures undo in reverse;
// list reads both and reports where they disagree (reconcile).
type snippetState struct {
	sites *sites
	h     Helper
}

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
	helper.NginxSnippetInfo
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
	helper.NginxSnippetResult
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

// catalogue reads the catalogue with the files' state for domain.
func (o *snippetState) catalogue(ctx context.Context, domain string) ([]helper.NginxSnippetInfo, error) {
	var cat helper.NginxSnippetListResult
	if err := o.h.Call(ctx, helper.ActionNginxSnippetList, helper.NginxSnippetListArgs{Domain: domain}, &cat); err != nil {
		return nil, nginxErr(err)
	}
	return cat.Snippets, nil
}

// list reads both sources for every catalogue entry of siteID and reconciles them.
func (o *snippetState) list(siteID string) (*siteSnippetList, error) {
	st, err := o.sites.get(siteID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := ctxHelper()
	defer cancel()
	cat, err := o.catalogue(ctx, st.Domain)
	if err != nil {
		return nil, err
	}
	state, err := o.vhostState(ctx, st.Domain)
	if err != nil {
		return nil, err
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
	return out, nil
}

// preview renders a snippet for siteID without writing files.
func (o *snippetState) preview(siteID, name string, vars map[string]string) (*helper.NginxSnippetResult, error) {
	st, err := o.sites.get(siteID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := ctxHelper()
	defer cancel()
	var out helper.NginxSnippetResult
	if err := o.h.Call(ctx, helper.ActionNginxSnippetPreview, helper.NginxSnippetArgs{Domain: st.Domain, Name: name, Vars: vars}, &out); err != nil {
		return nil, nginxErr(err)
	}
	return &out, nil
}

func rowIndex(list []SiteSnippet, name string) int {
	return slices.IndexFunc(list, func(x SiteSnippet) bool { return x.Name == name })
}

// vhostState reads the site vhost's ownership state ("" when there is none).
func (o *snippetState) vhostState(ctx context.Context, domain string) (string, error) {
	var out helper.NginxFileReadResult
	err := o.h.Call(ctx, helper.ActionNginxFileRead, helper.NginxFileArgs{Name: domain + ".conf"}, &out)
	var he *helper.Error
	switch {
	case errors.As(err, &he) && he.Code == helper.CodeNotFound:
		return "", nil
	case err != nil:
		return "", nginxErr(err)
	}
	return out.State, nil
}

// storeRow writes only the snippets column (the other columns belong to site
// saves).
func (o *snippetState) storeRow(id int64, list []SiteSnippet) error {
	raw, _ := json.Marshal(list)
	_, err := o.sites.db.Exec(`UPDATE sites SET snippets = ?, updated_at = ? WHERE id = ?`, string(raw), time.Now().Unix(), id)
	return err
}

// rerender writes the site's vhost with the given snippet list. It is a
// no-op (false) when the vhost is not the panel's to re-render.
func (o *snippetState) rerender(ctx context.Context, st *Site, list []SiteSnippet, state string) (bool, error) {
	if st.Status != "active" || vhostWarning(st, state) != "" {
		return false, nil
	}
	cp := *st
	cp.Snippets, cp.resetEdited = list, false
	if err := o.h.Call(ctx, helper.ActionNginxWriteVhost, vhostArgs(&cp, cp.PHPVersion, false), nil); err != nil {
		return false, err
	}
	return true, nil
}

// enable turns a snippet on (or changes its variables). Order: write the
// snippet files, store the row with the resolved variables, re-render the
// vhost; a failure undoes the earlier steps in reverse.
func (o *snippetState) enable(siteID, name string, vars map[string]string, reset bool) (*snippetEnableResult, error) {
	return mutateResult(&o.sites.mu, func(ctx context.Context) (*snippetEnableResult, error) {
		st, err := o.sites.get(siteID)
		if err != nil {
			return nil, err
		}
		state, err := o.vhostState(ctx, st.Domain)
		if err != nil {
			return nil, err
		}
		prev := st.Snippets
		prevIdx := rowIndex(prev, name)
		// undoFiles puts the snippet files back to the state before this request.
		undoFiles := helperUndo(o.h, helper.ActionNginxSnippetRemove, helper.NginxSnippetArgs{Domain: st.Domain, Name: name, Reset: true})
		if prevIdx >= 0 {
			undoFiles = helperUndo(o.h, helper.ActionNginxSnippetApply,
				helper.NginxSnippetArgs{Domain: st.Domain, Name: name, Vars: prev[prevIdx].Vars, Reset: true})
		}
		w := vhostWarning(st, state)
		var res helper.NginxSnippetResult
		var rendered bool
		var list []SiteSnippet
		label := stepLabel(st.Domain, name)
		plan := newStepPlan(ctx, o.h, nginxErr)
		plan.do(label("apply files"), func() error {
			if err := o.h.Call(ctx, helper.ActionNginxSnippetApply,
				helper.NginxSnippetArgs{Domain: st.Domain, Name: name, Vars: vars, Reset: reset}, &res); err != nil {
				return nginxErr(err)
			}
			return nil
		}, undoFiles)
		plan.do(label("store row"), func() error {
			list = slices.Clone(prev)
			entry := SiteSnippet{Name: name, Vars: res.Vars}
			if prevIdx >= 0 {
				list[prevIdx] = entry
			} else {
				list = append(list, entry)
			}
			return o.storeRow(st.ID, list)
		}, func(context.Context) error { return o.storeRow(st.ID, prev) })
		plan.do(label("re-render vhost"), func() (err error) {
			if rendered, err = o.rerender(ctx, st, list, state); err != nil {
				return nginxErr(err)
			}
			return nil
		}, nil)
		if err := plan.run(); err != nil {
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
}

// disable turns a snippet off. Order: re-render the vhost without it, store
// the row, remove the files; a failure undoes the earlier steps in reverse.
// A snippet with no row but its file on disk (driftFileWithoutRow) only has
// its file removed; with neither it is not found.
func (o *snippetState) disable(siteID, name string, reset bool) (*snippetDisableResult, error) {
	return mutateResult(&o.sites.mu, func(ctx context.Context) (*snippetDisableResult, error) {
		st, err := o.sites.get(siteID)
		if err != nil {
			return nil, err
		}
		prev := st.Snippets
		i := rowIndex(prev, name)
		state, err := o.vhostState(ctx, st.Domain)
		if err != nil {
			return nil, err
		}
		w := vhostWarning(st, state)
		label := stepLabel(st.Domain, name)
		removeArgs := helper.NginxSnippetArgs{Domain: st.Domain, Name: name, Reset: reset}
		if i < 0 {
			cat, err := o.catalogue(ctx, st.Domain)
			if err != nil {
				return nil, err
			}
			if j := slices.IndexFunc(cat, func(x helper.NginxSnippetInfo) bool { return x.Name == name }); j < 0 || !cat[j].Applied {
				return nil, api.Err(fiber.StatusNotFound, "not_found", "this snippet is not enabled for the site")
			}
			if err := o.h.Call(ctx, helper.ActionNginxSnippetRemove, removeArgs, nil); err != nil {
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
			_, err := o.rerender(ctx, st, prev, state)
			return err
		}
		plan := newStepPlan(ctx, o.h, nginxErr)
		plan.do(label("re-render vhost"), func() (err error) {
			if rendered, err = o.rerender(ctx, st, list, state); err != nil {
				return nginxErr(err)
			}
			return nil
		}, restoreVhost)
		plan.do(label("store row"), func() error { return o.storeRow(st.ID, list) },
			func(context.Context) error { return o.storeRow(st.ID, prev) })
		plan.call(label("remove files"), helper.ActionNginxSnippetRemove, removeArgs, "", nil)
		if err := plan.run(); err != nil {
			return nil, err
		}
		return &snippetDisableResult{
			Name:           name,
			VhostRendered:  rendered,
			Warning:        w,
			WarningMessage: warningText[w],
		}, nil
	})
}

// resetVhost renders the site's vhost from the template again, discarding hand edits.
func (o *snippetState) resetVhost(siteID string) error {
	return mutate(&o.sites.mu, func(ctx context.Context) error {
		st, err := o.sites.get(siteID)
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
		if err := o.h.Call(ctx, helper.ActionNginxWriteVhost, vhostArgs(&cp, cp.PHPVersion, false), nil); err != nil {
			return nginxErr(err)
		}
		return nil
	})
}

// saveFile stages, writes, reloads and rolls back an nginx file under sites.mu.
func (o *snippetState) saveFile(name, content string) (*helper.NginxFileReadResult, error) {
	return mutateResult(&o.sites.mu, func(ctx context.Context) (*helper.NginxFileReadResult, error) {
		if err := o.h.Call(ctx, helper.ActionNginxFileSave, helper.NginxFileSaveArgs{Name: name, Content: content}, nil); err != nil {
			return nil, nginxErr(err)
		}
		var out helper.NginxFileReadResult
		if err := o.h.Call(ctx, helper.ActionNginxFileRead, helper.NginxFileArgs{Name: name}, &out); err != nil {
			return nil, nginxErr(err)
		}
		return &out, nil
	})
}

// stepLabel names a step for runSteps' log line: which snippet of which site.
func stepLabel(domain, name string) func(string) string {
	return func(what string) string { return fmt.Sprintf("nginx snippet %s of %s: %s", name, domain, what) }
}
