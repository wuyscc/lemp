package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/api"
	"meow/internal/helper"
)

// snippetState is the one owner of "is this snippet applied on this site".
// Two sources answer it: the site's store row (sites.snippets: the panel's
// intent and the resolved variables) and the files on disk, which the helper
// reports through nginx.snippet.list (Applied: the server-block file exists
// and still carries the snippet header). enable and disable change both, in
// the orders documented with nginx.snippet.* in helper/protocol.go, as steps
// that undo in reverse (runSteps); list reads both and reports where they
// disagree (reconcile). An inverse that fails is named in the error, and the
// drift it leaves shows in list. Callers hold sites.mu around enable and
// disable.
type snippetState struct {
	db *sql.DB
	h  Helper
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
	driftRowWithoutFile: "The panel has this snippet enabled, but its file is missing or was edited by hand. Save its settings to write the file again, or disable it.",
	driftFileWithoutRow: "A file of this snippet is on disk, but the panel does not have the snippet enabled. Enable it to take the file over, or disable it to remove the file.",
}

// warningText is the message the UI shows for a vhost warning (vhostWarning).
var warningText = map[string]string{
	warnUserEdited: "This site's nginx config was edited by hand, so the panel does not re-render it. Enabling or disabling a snippet does not add or remove its include; add or remove the include line in the file yourself, or reset the config to the template.",
	warnImported:   "This site's nginx config is the installer's and the panel does not re-render it until the site is saved. Enabling a snippet does not add its include yet.",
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

// snippetChange is what enable and disable did.
type snippetChange struct {
	res      helper.NginxSnippetResult // the applied files (enable only)
	rendered bool                      // the vhost was re-rendered
	warning  string                    // why it was not ("" = it was, or nothing to do)
}

// catalogue reads the catalogue with the files' state for domain.
func (o *snippetState) catalogue(ctx context.Context, domain string) ([]helper.NginxSnippetInfo, error) {
	var cat helper.NginxSnippetListResult
	if err := o.h.Call(ctx, helper.ActionNginxSnippetList, helper.NginxSnippetListArgs{Domain: domain}, &cat); err != nil {
		return nil, nginxErr(err)
	}
	return cat.Snippets, nil
}

// list reads both sources for every catalogue entry and reconciles them.
func (o *snippetState) list(ctx context.Context, st *Site) (*siteSnippetList, error) {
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
	_, err := o.db.Exec(`UPDATE sites SET snippets = ?, updated_at = ? WHERE id = ?`, string(raw), time.Now().Unix(), id)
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
func (o *snippetState) enable(ctx context.Context, st *Site, name string, vars map[string]string, reset bool) (*snippetChange, error) {
	state, err := o.vhostState(ctx, st.Domain)
	if err != nil {
		return nil, err
	}
	prev := st.Snippets
	prevIdx := rowIndex(prev, name)
	// undoFiles puts the snippet files back to the state before this request.
	undoFiles := helperCall(ctx, o.h, helper.ActionNginxSnippetRemove, helper.NginxSnippetArgs{Domain: st.Domain, Name: name, Reset: true})
	if prevIdx >= 0 {
		undoFiles = helperCall(ctx, o.h, helper.ActionNginxSnippetApply,
			helper.NginxSnippetArgs{Domain: st.Domain, Name: name, Vars: prev[prevIdx].Vars, Reset: true})
	}
	ch := &snippetChange{warning: vhostWarning(st, state)}
	var list []SiteSnippet
	label := stepLabel(st.Domain, name)
	undoErrs, err := runSteps([]step{
		{name: label("apply files"), undo: undoFiles, do: func() error {
			if err := o.h.Call(ctx, helper.ActionNginxSnippetApply,
				helper.NginxSnippetArgs{Domain: st.Domain, Name: name, Vars: vars, Reset: reset}, &ch.res); err != nil {
				return nginxErr(err)
			}
			return nil
		}},
		{name: label("store row"), do: func() error {
			list = slices.Clone(prev)
			entry := SiteSnippet{Name: name, Vars: ch.res.Vars}
			if prevIdx >= 0 {
				list[prevIdx] = entry
			} else {
				list = append(list, entry)
			}
			return o.storeRow(st.ID, list)
		}, undo: func() error { return o.storeRow(st.ID, prev) }},
		{name: label("re-render vhost"), do: func() (err error) {
			if ch.rendered, err = o.rerender(ctx, st, list, state); err != nil {
				return nginxErr(err)
			}
			return nil
		}},
	})
	if err != nil {
		return nil, unfinished(err, undoErrs)
	}
	return ch, nil
}

// disable turns a snippet off. Order: re-render the vhost without it, store
// the row, remove the files; a failure undoes the earlier steps in reverse.
// A snippet with no row but its file on disk (driftFileWithoutRow) only has
// its file removed; with neither it is not found.
func (o *snippetState) disable(ctx context.Context, st *Site, name string, reset bool) (*snippetChange, error) {
	prev := st.Snippets
	i := rowIndex(prev, name)
	state, err := o.vhostState(ctx, st.Domain)
	if err != nil {
		return nil, err
	}
	ch := &snippetChange{warning: vhostWarning(st, state)}
	label := stepLabel(st.Domain, name)
	remove := step{name: label("remove files"), do: helperDo(ctx, o.h, nginxErr, helper.ActionNginxSnippetRemove,
		helper.NginxSnippetArgs{Domain: st.Domain, Name: name, Reset: reset})}
	if i < 0 {
		cat, err := o.catalogue(ctx, st.Domain)
		if err != nil {
			return nil, err
		}
		if j := slices.IndexFunc(cat, func(x helper.NginxSnippetInfo) bool { return x.Name == name }); j < 0 || !cat[j].Applied {
			return nil, api.Err(fiber.StatusNotFound, "not_found", "this snippet is not enabled for the site")
		}
		if err := remove.do(); err != nil {
			return nil, err
		}
		return ch, nil
	}
	list := slices.Delete(slices.Clone(prev), i, i+1)
	restoreVhost := func() error {
		if !ch.rendered {
			return nil
		}
		_, err := o.rerender(ctx, st, prev, state)
		return err
	}
	undoErrs, err := runSteps([]step{
		{name: label("re-render vhost"), undo: restoreVhost, do: func() (err error) {
			if ch.rendered, err = o.rerender(ctx, st, list, state); err != nil {
				return nginxErr(err)
			}
			return nil
		}},
		{name: label("store row"), do: func() error { return o.storeRow(st.ID, list) },
			undo: func() error { return o.storeRow(st.ID, prev) }},
		remove,
	})
	if err != nil {
		return nil, unfinished(err, undoErrs)
	}
	return ch, nil
}

// stepLabel names a step for runSteps' log line: which snippet of which site.
func stepLabel(domain, name string) func(string) string {
	return func(what string) string { return fmt.Sprintf("nginx snippet %s of %s: %s", name, domain, what) }
}

// unfinishedNote ends the error message when an inverse failed: the row and
// the files may now disagree, and the snippet list shows how.
const unfinishedNote = " The rollback did not finish, so the snippet's file and the panel's record may disagree; the site's snippet list shows the drift."

// unfinished is err, told that the rollback did not finish when an inverse
// failed (runSteps logged each one).
func unfinished(err error, undoErrs []error) error {
	if len(undoErrs) == 0 {
		return err
	}
	var ae *api.Error
	if errors.As(err, &ae) {
		cp := *ae
		cp.Message = strings.TrimSpace(cp.Message) + unfinishedNote
		return &cp
	}
	log.Printf("nginx snippet change failed: %v", err)
	return api.Err(fiber.StatusInternalServerError, "internal", "internal error."+unfinishedNote)
}
