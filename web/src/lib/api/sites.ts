import { api, apiList } from './client.js';

export type Redirect = { from: string; to: string; code: 301 | 302 };

export type Site = {
	id: number;
	domain: string;
	user: string;
	dir: string;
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

export const listSites = (query: string, f: typeof fetch = fetch) => apiList<Site>(`sites?${query}`, f);
export const getSite = (id: number | string, f: typeof fetch = fetch) => api<Site>('GET', `sites/${id}`, undefined, f);
export const createSite = (body: unknown, f: typeof fetch = fetch) => api<Site>('POST', 'sites', body, f);
export const updateSite = (id: number, body: unknown, f: typeof fetch = fetch) => api<void>('PUT', `sites/${id}`, body, f);
export const deleteSite = (id: number, f: typeof fetch = fetch) => api<void>('DELETE', `sites/${id}`, undefined, f);
export const listImportableSites = (f: typeof fetch = fetch) => api<ImportableSite[]>('GET', 'sites/importable', undefined, f);
export const importSites = (domains: string[], f: typeof fetch = fetch) =>
	api<Site[]>('POST', 'sites/import', { domains }, f);
