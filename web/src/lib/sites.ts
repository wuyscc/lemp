import { setError } from 'sveltekit-superforms';
import { ApiError } from '#lib/api.js';
import type { Redirect } from '#lib/schemas/sites.js';

export type Site = {
	id: number;
	domain: string;
	status: 'active' | 'disabled';
	php_version: string;
	root: string;
	doc_root: string;
	redirects: Redirect[];
	ssl: boolean;
	/** Installer vhost adopted as is; the first save re-renders it and replaces its custom nginx config. */
	imported: boolean;
	basic_auth: { user: string } | null;
	/** Opt-in uptime probe of the site's own domain. */
	monitor: boolean;
	monitor_path: string;
	pool: { pm: 'static' | 'dynamic' | 'ondemand'; max_children: number };
	ini: Record<string, number>;
	created_at: string;
	updated_at: string;
};

export type ImportableSite = {
	domain: string;
	type: string;
	php: string;
	root: string;
	ssl: boolean;
	importable: boolean;
	reason?: string;
};

export type PhpInfo = {
	versions: { version: string; fpm_service: string; ini: Record<string, number> }[];
	ini_limits: Record<string, { min: number; max: number; unit?: string }>;
	pool_limits: { pm: string[]; max_children: { min: number; max: number } };
};

/** PUT /sites/:id replaces the whole site, so every tab sends the stored values plus its own changes. */
export function siteBody(s: Site, patch: Record<string, unknown>) {
	return {
		domain: s.domain,
		status: s.status,
		php_version: s.php_version,
		root: s.root,
		redirects: s.redirects,
		ssl: s.ssl,
		monitor: s.monitor,
		monitor_path: s.monitor_path,
		basic_auth: s.basic_auth ? { user: s.basic_auth.user, password: '' } : null,
		pool: s.pool,
		ini: s.ini,
		...patch
	};
}

/** API basic_auth value from the flat form fields. */
export const authBody = (v: { auth_enabled: boolean; auth_user: string; auth_password: string }) =>
	v.auth_enabled ? { user: v.auth_user, password: v.auth_password } : null;

const renamed: Record<string, string> = {
	'basic_auth.user': 'auth_user',
	'basic_auth.password': 'auth_password',
	'pool.pm': 'pm',
	'pool.max_children': 'max_children'
};

/**
 * Puts API field errors onto the form. Returns the message to show in the
 * non-field alert block (all of it when no field is mapped).
 */
export function applyApiError(form: Parameters<typeof setError>[0], e: unknown): string {
	if (!(e instanceof ApiError)) throw e;
	let unmapped = e.fields.length === 0;
	for (const f of e.fields) {
		const name = renamed[f.field] ?? f.field;
		// A field this form has no input for would be swallowed; surface the API message instead.
		if (name.split(/[.[]/)[0] in form.data) setError(form, name as never, f.message);
		else unmapped = true;
	}
	return unmapped ? e.message : '';
}
