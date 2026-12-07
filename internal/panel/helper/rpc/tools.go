package rpc

import "slices"

// toolCatalog is the whole allowlist in display order. wp_install and
// laravel_new create a new site and refuse an existing vhost, so they require
// the domain to be free; the panel imports the site afterwards (site.scan).
var toolCatalog = []ToolSpec{
	{ID: ToolWPInstall, Domain: "new", PHP: true, PMA: true, Admin: true},
	{ID: ToolLaravelNew, Domain: "new", PHP: true, DB: true, PMA: true},
	{ID: ToolPMAInstall},
	{ID: ToolPMAAttach, Domain: "site"},
	{ID: ToolPMARemove},
	{ID: ToolPHPSet, PHP: true, Settings: true},
	{ID: ToolPHPShow, PHP: true},
	{ID: ToolComposerInstall},
	{ID: ToolTuneShow},
	{ID: ToolStatus},
	{ID: ToolVerify},
	{ID: ToolVersions},
}

var toolSpecs = func() map[string]ToolSpec {
	m := make(map[string]ToolSpec, len(toolCatalog))
	for _, sp := range toolCatalog {
		m[sp.ID] = sp
	}
	return m
}()

// ToolSpecs returns the allowlisted tool specifications in catalog order.
func ToolSpecs() []ToolSpec { return slices.Clone(toolCatalog) }

// ToolIDs lists the tool ids tools.run accepts.
func ToolIDs() []string {
	ids := make([]string, 0, len(toolSpecs))
	for id := range toolSpecs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
