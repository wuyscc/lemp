package snippets

import "errors"

func boolVar(name, label, def, help string) Var {
	return Var{Name: name, Label: label, Kind: KindBool, Default: def, Help: help}
}

var catalogue = []Snippet{
	{
		Name: "wordpress-hardening", Title: "WordPress hardening",
		Description: "Blocks PHP in uploads and public access to wp-config.php, readme.html and license.txt.",
		Vars: []Var{
			boolVar("protect_core_files", "Hide wp-config.php, readme and license", "true", ""),
			boolVar("block_xmlrpc", "Block xmlrpc.php", "false", "Breaks Jetpack and the mobile apps."),
		},
	},
	{
		Name: "laravel", Title: "Laravel rules",
		Description: "No PHP from the public storage link; quiet favicon and robots logs.",
		Vars: []Var{
			{Name: "storage_path", Label: "Public storage URL path", Kind: KindPath, Default: "/storage/"},
		},
	},
	{
		Name: "security-headers", Title: "Security headers",
		Description: "nosniff, frame options, referrer policy, permissions policy and optional HSTS. A location with its own add_header does not inherit them.",
		Vars: []Var{
			{Name: "frame_options", Label: "X-Frame-Options", Kind: KindEnum, Default: "SAMEORIGIN", Options: []string{"DENY", "SAMEORIGIN"}},
			{Name: "referrer_policy", Label: "Referrer-Policy", Kind: KindEnum, Default: "strict-origin-when-cross-origin",
				Options: []string{"no-referrer", "same-origin", "strict-origin", "strict-origin-when-cross-origin"}},
			boolVar("permissions_policy", "Disable camera, microphone and geolocation", "true", ""),
			boolVar("hsts", "Strict-Transport-Security", "false", "Only enable once HTTPS works for good."),
			{Name: "hsts_max_age", Label: "HSTS max-age (seconds)", Kind: KindInt, Default: "15552000", Min: 300, Max: 63072000},
			boolVar("hsts_subdomains", "HSTS includeSubDomains", "false", ""),
		},
	},
	{
		Name: "static-cache", Title: "Static asset caching",
		Description: "Long expiry for css, js, images and fonts.",
		Vars: []Var{
			{Name: "expires", Label: "Expires", Kind: KindDuration, Default: "30d"},
			boolVar("access_log_off", "Do not log asset requests", "true", ""),
		},
	},
	{
		Name: "gzip", Title: "Gzip compression",
		Description: "Compress text responses. Brotli needs a module the nginx.org package lacks.",
		Vars: []Var{
			{Name: "level", Label: "Compression level", Kind: KindInt, Default: "5", Min: 1, Max: 9},
			{Name: "min_length", Label: "Minimum size (bytes)", Kind: KindInt, Default: "256", Min: 20, Max: 100000},
		},
	},
	{
		Name: "www-redirect", Title: "www redirect",
		Description: "Redirect between www and the bare domain. The site needs both names in server_name and the certificate.",
		Vars: []Var{
			{Name: "direction", Label: "Direction", Kind: KindEnum, Default: "to-non-www", Options: []string{"to-non-www", "to-www"}},
			{Name: "code", Label: "Status code", Kind: KindEnum, Default: "301", Options: []string{"301", "302", "307", "308"}},
		},
	},
	{
		Name: "reverse-proxy", Title: "Reverse proxy",
		Description: "Forward a path prefix to an upstream application.",
		Vars: []Var{
			{Name: "upstream", Label: "Upstream", Kind: KindUpstream, Required: true, Help: "http://127.0.0.1:3000"},
			{Name: "path", Label: "Path prefix", Kind: KindPath, Default: "/api/"},
			boolVar("websocket", "WebSocket upgrade", "false", ""),
			{Name: "read_timeout", Label: "Read timeout", Kind: KindDuration, Default: "60s"},
		},
	},
	{
		Name: "rate-limit", Title: "Rate limiting", HTTP: true,
		Description: "Limit requests per client address (429 beyond the limit).",
		Vars: []Var{
			{Name: "rate", Label: "Rate", Kind: KindInt, Default: "10", Min: 1, Max: 10000},
			{Name: "per", Label: "Per", Kind: KindEnum, Default: "s", Options: []string{"s", "m"}},
			{Name: "burst", Label: "Burst (0 = none)", Kind: KindInt, Default: "20", Min: 0, Max: 1000},
		},
	},
	{
		Name: "deny-dotfiles", Title: "Deny dotfiles",
		Description: "Deny hidden files (.git, .env, ...) and optionally backup and dump files.",
		Vars: []Var{
			boolVar("allow_well_known", "Keep /.well-known reachable", "true", "Needed for certificate checks."),
			boolVar("deny_backups", "Also deny .bak, .old, .sql, .swp, ~", "true", ""),
		},
	},
	{
		Name: "cors", Title: "CORS",
		Description: "Cross-origin headers and preflight answers.",
		Vars: []Var{
			{Name: "origin", Label: "Allowed origin", Kind: KindOrigin, Default: "*"},
			{Name: "methods", Label: "Methods", Kind: KindEnum, Default: "GET,HEAD,OPTIONS",
				Options: []string{"GET,HEAD,OPTIONS", "GET,POST,OPTIONS", "GET,POST,PUT,PATCH,DELETE,OPTIONS"}},
			boolVar("credentials", "Allow credentials", "false", "Needs a specific origin."),
			{Name: "max_age", Label: "Preflight cache (seconds)", Kind: KindInt, Default: "600", Min: 0, Max: 86400},
		},
		check: func(v map[string]string) error {
			if v["credentials"] == "true" && v["origin"] == "*" {
				return errors.New("variable credentials needs a specific origin, not *")
			}
			return nil
		},
	},
}
