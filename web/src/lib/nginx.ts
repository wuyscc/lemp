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
export type SiteSnippetInfo = SnippetInfo & { enabled: boolean; values: Record<string, string> };
export type SiteSnippets = {
	snippets: SiteSnippetInfo[];
	vhost_state: string;
	/** Why the site's vhost is not re-rendered; empty when it is. */
	warning: '' | 'vhost_user_edited' | 'vhost_imported';
};
export type SnippetPreview = { files: { name: string; content: string }[]; vars: Record<string, string>; output: string };
export type SnippetApplied = SnippetPreview & { name: string; vhost_rendered: boolean; warning: SiteSnippets['warning'] };

export const STATE_LABEL: Record<string, string> = {
	managed: 'Managed by the panel',
	'user-edited': 'Edited by hand',
	installer: 'Installer',
	snippet: 'Snippet'
};

export const WARNING_TEXT: Record<string, string> = {
	vhost_user_edited:
		"This site's nginx config was edited by hand, so the panel does not re-render it. Enabling or disabling a snippet does not add or remove its include; add or remove the include line in the file yourself, or reset the config to the template.",
	vhost_imported:
		"This site's nginx config is the installer's and the panel does not re-render it until the site is saved. Enabling a snippet does not add its include yet."
};

/** The form values for a catalogue entry: stored values over defaults. */
export function initialValues(vars: SnippetVar[], stored: Record<string, string> = {}): Record<string, string> {
	return Object.fromEntries(vars.map((v) => [v.name, stored[v.name] ?? v.default]));
}
