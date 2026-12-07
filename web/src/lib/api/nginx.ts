import type { SnippetVar } from '#lib/schemas/nginx.js';

export type NginxFile = { name: string; size: number; state: '' | 'managed' | 'user-edited' | 'installer' | 'snippet' };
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
	snippet: 'Snippet'
};

/** The form values for a catalogue entry: stored values over defaults. */
export function initialValues(vars: SnippetVar[], stored: Record<string, string> = {}): Record<string, string> {
	return Object.fromEntries(vars.map((v) => [v.name, stored[v.name] ?? v.default]));
}
