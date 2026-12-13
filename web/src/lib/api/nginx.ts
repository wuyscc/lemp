import type { SnippetVar } from '#lib/schemas/nginx.js';
import { api } from './client.js';

export type NginxFile = { name: string; size: number; state: '' | 'managed' | 'user-edited' | 'installer' | 'snippet' | 'snippet-orphan' };
export type NginxFileContent = { name: string; content: string; state: NginxFile['state'] };

export type SnippetInfo = {
	name: string;
	title: string;
	description: string;
	/** Also has an http-level part (a second file). */
	http: boolean;
	vars: SnippetVar[];
	applied: boolean;
};
/** Where the stored row (enabled) and the file on disk (applied) disagree; empty when they agree. */
export type SnippetDrift = '' | 'row_without_file' | 'file_without_row';
export type SiteSnippetInfo = SnippetInfo & {
	enabled: boolean;
	values: Record<string, string>;
	drift: SnippetDrift;
	/** The drift's text, from the server. */
	drift_message: string;
};
export type SiteSnippets = {
	snippets: SiteSnippetInfo[];
	vhost_state: string;
	/** Why the site's vhost is not re-rendered; empty when it is. */
	warning: '' | 'vhost_user_edited' | 'vhost_imported';
	/** The warning's text, from the server. */
	warning_message: string;
};
export type SnippetPreview = { files: { name: string; content: string }[]; vars: Record<string, string>; output: string };
export type SnippetApplied = SnippetPreview & { name: string; vhost_rendered: boolean; warning: SiteSnippets['warning']; warning_message: string };

export const STATE_LABEL: Record<string, string> = {
	managed: 'Managed by the panel',
	'user-edited': 'Edited by hand',
	installer: 'Installer',
	snippet: 'Snippet',
	'snippet-orphan': 'Snippet of a deleted site'
};

/** The form values for a catalogue entry: stored values over defaults. */
export function initialValues(vars: SnippetVar[], stored: Record<string, string> = {}): Record<string, string> {
	return Object.fromEntries(vars.map((v) => [v.name, stored[v.name] ?? v.default]));
}

export const listNginxFiles = (f: typeof fetch = fetch) => api<NginxFile[]>('GET', 'nginx/files', undefined, f);
export const getNginxFileContent = (name: string, f: typeof fetch = fetch) =>
	api<NginxFileContent>('GET', `nginx/files/content?name=${encodeURIComponent(name)}`, undefined, f);
export const testNginxFile = (name: string, content: string, f: typeof fetch = fetch) =>
	api<{ ok: boolean; output: string }>('POST', 'nginx/files/test', { name, content }, f);
export const saveNginxFileContent = (name: string, content: string, f: typeof fetch = fetch) =>
	api<NginxFileContent>('PUT', 'nginx/files/content', { name, content }, f);

export const listSnippets = (f: typeof fetch = fetch) => api<SnippetInfo[]>('GET', 'nginx/snippets', undefined, f);
export const previewSnippet = (
	body: { domain: string; name: string; vars: Record<string, string> },
	f: typeof fetch = fetch
) => api<SnippetPreview>('POST', 'nginx/snippets/preview', body, f);

export const getSiteSnippets = (siteId: number, f: typeof fetch = fetch) =>
	api<SiteSnippets>('GET', `sites/${siteId}/snippets`, undefined, f);
export const previewSiteSnippet = (siteId: number, name: string, body: unknown, f: typeof fetch = fetch) =>
	api<SnippetPreview>('POST', `sites/${siteId}/snippets/${name}/preview`, body, f);
export const applySiteSnippet = (siteId: number, name: string, body: unknown, f: typeof fetch = fetch) =>
	api<SnippetApplied>('PUT', `sites/${siteId}/snippets/${name}`, body, f);
export const removeSiteSnippet = (siteId: number, name: string, f: typeof fetch = fetch) =>
	api<void>('DELETE', `sites/${siteId}/snippets/${name}`, undefined, f);
export const resetSiteVhost = (siteId: number, f: typeof fetch = fetch) =>
	api<void>('POST', `sites/${siteId}/vhost/reset`, undefined, f);
