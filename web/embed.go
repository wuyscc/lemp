// Package web embeds the built SvelteKit SPA.
package web

import "embed"

// Build is the adapter-static output. A placeholder keeps fresh clones compiling before `pnpm build`.
//
//go:embed all:build
var Build embed.FS
