import { api } from './client.js';
import type { HTTPSSetupState } from './sites.js';

export type ToolArg = {
	name: 'domain' | 'php' | 'db' | 'admin' | 'settings' | 'user' | 'db_name' | 'db_user';
	type: 'domain' | 'php' | 'bool' | 'wp_admin' | 'php_settings' | 'text';
	label: string;
	help?: string;
	required: boolean;
	options?: string[];
	fields?: { key: string; kind: SettingKind; example: string }[];
};

export type SettingKind = 'size' | 'int' | 'onoff' | 'timezone' | 'errlevel';

export type Tool = {
	id: string;
	label: string;
	description: string;
	group: 'apps' | 'pma' | 'php' | 'maintenance';
	/** new: the installer creates the site (domain must be free); existing: the domain must have a site. */
	site: '' | 'new' | 'existing';
	confirm: boolean;
	args: ToolArg[];
};

export const GROUPS: { id: Tool['group']; label: string }[] = [
	{ id: 'apps', label: 'WordPress & Laravel' },
	{ id: 'pma', label: 'phpMyAdmin' },
	{ id: 'php', label: 'PHP settings' },
	{ id: 'maintenance', label: 'Maintenance' }
];

export type JobState = 'running' | 'ok' | 'failed' | 'timeout';

export type ToolJob = {
	id: string;
	tool: string;
	domain?: string;
	state: JobState;
	exit_code: number;
	started_at: string;
	finished_at: string | null;
};

export type ToolSecret = { label: string; value: string };

export type ToolJobStatus = ToolJob & {
	output: string;
	offset: number;
	next_offset: number;
	truncated: boolean;
	error_code?: string;
	secrets?: ToolSecret[];
};

export const STATE_LABEL: Record<JobState, string> = { running: 'Running', ok: 'Done', failed: 'Failed', timeout: 'Timed out' };

/** Jobs started outside the tools catalog. */
export const PACKAGE_UPGRADE = 'packages.upgrade';
const BUILTIN_LABEL: Record<string, string> = {
	[PACKAGE_UPGRADE]: 'Package upgrade',
	'php.install': 'Install PHP',
	'php.ext.add': 'Install PHP extension',
	'security.clamav.install': 'Install ClamAV',
	'security.clamav.update': 'Update ClamAV signatures',
	'security.clamav.scan': 'ClamAV site scan'
};
const SCOPE_LABEL: Record<string, string> = { lemp: 'LEMP packages', system: 'System packages' };

export const toolLabel = (tools: Tool[], id: string) => tools.find((t) => t.id === id)?.label ?? BUILTIN_LABEL[id] ?? id;

/** The job's subtitle: its domain, or for a package upgrade the scope it upgrades. */
export const jobSubject = (tool: string, domain?: string) =>
	tool === PACKAGE_UPGRADE && domain ? SCOPE_LABEL[domain] ?? domain :
		tool === 'security.clamav.scan' ? domain || 'All active sites' : domain;

/** Seconds between two ISO times (now when not finished), as "1m 05s". */
export function duration(start: string, end: string | null): string {
	const s = Math.max(0, Math.round(((end ? new Date(end) : new Date()).getTime() - new Date(start).getTime()) / 1000));
	return s < 60 ? `${s}s` : `${Math.floor(s / 60)}m ${String(s % 60).padStart(2, '0')}s`;
}

export const listTools = (f: typeof fetch = fetch) => api<Tool[]>('GET', 'tools', undefined, f);
export const runTool = (id: string, body: unknown, f: typeof fetch = fetch) =>
	api<{ job: string }>('POST', `tools/${id}/run`, body, f);
export const listToolJobs = (f: typeof fetch = fetch) => api<ToolJob[]>('GET', 'tools/jobs', undefined, f);
export const getToolJob = (id: string, offset: number, f: typeof fetch = fetch) =>
	api<ToolJobStatus>('GET', `tools/jobs/${id}?offset=${offset}`, undefined, f);

export type ToolHTTPS = { site_id?: number; state: HTTPSSetupState; error?: string; www_skipped?: boolean };
export const getToolHTTPS = (id: string, f: typeof fetch = fetch) =>
	api<ToolHTTPS | null>('GET', `tools/jobs/${id}/https`, undefined, f);

export type ToolSite = { site_id?: number; state: 'pending' | 'ready' | 'failed'; error?: string };
export const getToolSite = (id: string, f: typeof fetch = fetch) =>
	api<ToolSite | null>('GET', `tools/jobs/${id}/site`, undefined, f);
