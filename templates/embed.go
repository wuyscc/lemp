// Package templates embeds the nginx and systemd configuration templates.
package templates

import "embed"

// FS holds every nginx vhost/pma config and panel systemd/nginx template.
//
//go:embed *.conf panel/*
var FS embed.FS
