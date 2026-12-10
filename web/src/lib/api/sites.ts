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
	http_port: number;
	https_port: number;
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
	http_port: number;
	https_port: number;
	importable: boolean;
	reason?: string;
};

export const listSites = (query: string, f: typeof fetch = fetch) => apiList<Site>(`sites?${query}`, f);
export const getSite = (id: number | string, f: typeof fetch = fetch) => api<Site>('GET', `sites/${id}`, undefined, f);
export type SiteDatabase = { name: string; user: string; password: string };
export const createSite = (body: unknown, f: typeof fetch = fetch) => api<Site & { database?: SiteDatabase }>('POST', 'sites', body, f);
export const updateSite = (id: number, body: unknown, f: typeof fetch = fetch) => api<void>('PUT', `sites/${id}`, body, f);
export const deleteSite = (id: number, deleteFiles = false, f: typeof fetch = fetch) => api<void>('DELETE', `sites/${id}${deleteFiles ? '?delete_files=true' : ''}`, undefined, f);
export const listImportableSites = (f: typeof fetch = fetch) => api<ImportableSite[]>('GET', 'sites/importable', undefined, f);
export const importSites = (domains: string[], f: typeof fetch = fetch) =>
	api<Site[]>('POST', 'sites/import', { domains }, f);

export type HTTPSSetupState = 'idle' | 'waiting_for_app' | 'queued' | 'issuing' | 'activating' | 'ready' | 'failed';

export const pendingHTTPS = (state?: HTTPSSetupState) =>
	state === 'waiting_for_app' || state === 'queued' || state === 'issuing' || state === 'activating';

export const HTTPS_STEP = {
	idle: '', waiting_for_app: 'Waiting for the application install…', queued: 'Waiting to set up HTTPS…',
	issuing: 'Requesting a Let’s Encrypt certificate…', activating: 'Enabling HTTPS and HTTP/2…',
	ready: 'HTTPS and HTTP/2 enabled', failed: 'HTTPS setup needs attention'
} satisfies Record<HTTPSSetupState, string>;

export type SiteHTTPS = {
	state: HTTPSSetupState;
	error?: string;
	certificate: import('./certs.js').Cert | null;
	can_activate: boolean;
};

export const getSiteHTTPS = (id: number, f: typeof fetch = fetch) =>
	api<SiteHTTPS>('GET', `sites/${id}/https`, undefined, f);
export const queueSiteHTTPS = (id: number, email: string, f: typeof fetch = fetch) =>
	api<SiteHTTPS>('POST', `sites/${id}/https`, { email }, f);
export const disableSiteHTTPS = (id: number, f: typeof fetch = fetch) =>
	api<SiteHTTPS>('DELETE', `sites/${id}/https`, undefined, f);

export function siteURL(site: Site): string {
	const port = site.ssl ? site.https_port : site.http_port;
	const standard = site.ssl ? 443 : 80;
	return `${site.ssl ? 'https' : 'http'}://${site.domain}${port === standard ? '' : `:${port}`}`;
}
