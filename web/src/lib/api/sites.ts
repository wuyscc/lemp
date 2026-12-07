import { applyApiError, type SuperForm } from '#lib/errors.js';
import type { Redirect } from '#lib/schemas/sites.js';
import { api, apiList } from './client.js';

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

export const SITE_FIELD_RENAMES: Record<string, string> = {
	'basic_auth.user': 'auth_user',
	'basic_auth.password': 'auth_password',
	'pool.pm': 'pm',
	'pool.max_children': 'max_children'
};

/** Maps site API field errors onto a site form using `SITE_FIELD_RENAMES`. */
export function siteFormError(form: SuperForm, e: unknown): string {
	return applyApiError(form, e, SITE_FIELD_RENAMES);
}

export const listSites = (query: string, f: typeof fetch = fetch) => apiList<Site>(`sites?${query}`, f);
export const getSite = (id: number | string, f: typeof fetch = fetch) => api<Site>('GET', `sites/${id}`, undefined, f);
export const createSite = (body: unknown, f: typeof fetch = fetch) => api<Site>('POST', 'sites', body, f);
export const updateSite = (id: number, body: unknown, f: typeof fetch = fetch) => api<void>('PUT', `sites/${id}`, body, f);
export const deleteSite = (id: number, f: typeof fetch = fetch) => api<void>('DELETE', `sites/${id}`, undefined, f);
export const listImportableSites = (f: typeof fetch = fetch) => api<ImportableSite[]>('GET', 'sites/importable', undefined, f);
export const importSites = (domains: string[], f: typeof fetch = fetch) =>
	api<Site[]>('POST', 'sites/import', { domains }, f);
export const getPhpInfo = (f: typeof fetch = fetch) => api<PhpInfo>('GET', 'php', undefined, f);
export const updatePhpIni = (version: string, body: { ini: Record<string, number> }, f: typeof fetch = fetch) =>
	api<void>('PUT', `php/${version}/ini`, body, f);
