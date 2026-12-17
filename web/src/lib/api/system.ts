import { api } from './client.js';

export type Env = { os: string; family: string; db: { engine: string; service: string }; php: string[] };
export type SearchHit = { type: string; id: number; title: string; subtitle: string; href: string };

export type Metrics = {
	cpu_percent: number | null;
	cores: number;
	mem: { total: number; used: number; available: number } | null;
	swap: { total: number; used: number } | null;
	disk: { path: string; total: number; used: number; free: number } | null;
	load: [number, number, number] | null;
	uptime_seconds: number | null;
};

export type ServiceStatus = 'active' | 'inactive' | 'failed' | 'unknown' | 'on_demand';
export type ServiceAction = 'start' | 'stop' | 'restart' | 'reload';
export type ServiceTestResult = { ok: boolean; output: string };

export type Service = {
	unit: string;
	name: string;
	kind: 'nginx' | 'php-fpm' | 'database' | 'ssh' | 'firewall' | 'fail2ban' | 'clamav' | 'certbot' | 'panel';
	status: ServiceStatus;
	read_only?: boolean;
	test_config?: boolean;
};

export type LogFile = { id: string; label: string; group: 'nginx' | 'sites' | 'php-fpm' | 'database' };

/** nginx_restarting: after a change, nginx restarts a few seconds later and the panel may reconnect. */
export type Timezone = { zone: string; zones: string[]; nginx_restarting?: boolean };
export const getTimezone = (f: typeof fetch = fetch) => api<Timezone>('GET', 'system/timezone', undefined, f);
export const setTimezone = (zone: string, f: typeof fetch = fetch) => api<Timezone>('PUT', 'system/timezone', { zone }, f);

export type ACMEEmail = { email: string };
export const getACMEEmail = (f: typeof fetch = fetch) => api<ACMEEmail>('GET', 'system/acme-email', undefined, f);
export const setACMEEmail = (email: string, f: typeof fetch = fetch) => api<ACMEEmail>('PUT', 'system/acme-email', { email }, f);

export const getMetrics = (f: typeof fetch = fetch) => api<Metrics>('GET', 'system/metrics', undefined, f);
export const getEnv = (f: typeof fetch = fetch) => api<Env>('GET', 'system/env', undefined, f);
export const listServices = (f: typeof fetch = fetch) => api<Service[]>('GET', 'services', undefined, f);
export const serviceAction = (unit: string, action: ServiceAction, f: typeof fetch = fetch) =>
	api<void>('POST', `services/${encodeURIComponent(unit)}/${action}`, undefined, f);
export const testServiceConfig = (unit: string, f: typeof fetch = fetch) =>
	api<ServiceTestResult>('POST', `services/${encodeURIComponent(unit)}/test`, undefined, f);
export const listLogs = (f: typeof fetch = fetch) => api<LogFile[]>('GET', 'logs', undefined, f);
export const tailLog = (file: string, query: string, f: typeof fetch = fetch) =>
	api<{ lines: string[] }>('GET', `logs/${encodeURIComponent(file)}?${query}`, undefined, f);
export const search = (q: string, f: typeof fetch = fetch) =>
	api<SearchHit[]>('GET', `search?q=${encodeURIComponent(q)}`, undefined, f);

export type ReleaseStatus = {
	current: string;
	latest?: string;
	release_url?: string;
	status?: 'development' | 'update_available' | 'ahead' | 'up_to_date';
	checked_at?: string;
	next_check_at?: string;
	check_failed: boolean;
	server_time: string;
};

export type ReleaseNotes = {
	version: string;
	sha256?: string;
	release_url?: string;
	notes: string;
	notes_unavailable?: boolean;
};

export type SelfUpdateStart = {
	id: string;
	unit: string;
	from_version: string;
	target_version: string;
};

export type ReleaseApproval = { version: string; sha256: string };

export type SelfUpdateStatus = {
	version: string;
	state: 'running' | 'completed' | 'failed' | 'interrupted';
};

export const getReleaseStatus = () => api<ReleaseStatus>('GET', 'system/version');
export const checkRelease = (mode: 'if_due' | 'force') =>
	api<ReleaseStatus>('POST', 'system/version/check', { mode });
export const getReleaseNotes = () => api<ReleaseNotes>('GET', 'system/version/notes');
export const startSelfUpdate = (approval: ReleaseApproval) =>
	api<SelfUpdateStart>('POST', 'system/version/update', approval);
export const getSelfUpdateStatus = (id: string) => api<SelfUpdateStatus>('GET', `system/version/update/${encodeURIComponent(id)}`);

export type AdvisoryFindingStatus = 'fix_available' | 'no_fix_yet' | 'eol_branch';

export type AdvisorySummary = {
	critical: number;
	high: number;
	medium: number;
	low: number;
	kev: number;
	eol: number;
	fix_available: number;
};

export type AdvisoryFinding = {
	component: string;
	package: string;
	installed: string;
	candidate?: string;
	id: string;
	severity: string;
	cvss?: number;
	kev?: boolean;
	summary?: string;
	url?: string;
	fixed?: string;
	status: AdvisoryFindingStatus;
};

export type AdvisoryEOLNotice = {
	component: string;
	package: string;
	branch: string;
	installed: string;
	eol_date: string;
};

export type AdvisoryReport = {
	feed_generated_at: string;
	checked_at: string;
	stale: boolean;
	error?: string;
	summary: AdvisorySummary;
	findings: AdvisoryFinding[];
	eol: AdvisoryEOLNotice[];
};

export type PackageStatus = {
	checked_at?: string;
	updates: { name: string; installed: string; candidate: string }[];
	stale: boolean;
	error?: string;
	advisories?: AdvisoryReport;
};
export const getPackageStatus = (f: typeof fetch = fetch) => api<PackageStatus>('GET', 'system/packages', undefined, f);
export const checkPackages = () => api<PackageStatus>('POST', 'system/packages/check');

/** lemp: nginx, PHP and database packages; system: every upgradable package. */
export type PackageScope = 'lemp' | 'system';
export const getSystemPackageStatus = (f: typeof fetch = fetch) => api<PackageStatus>('GET', 'system/packages/system', undefined, f);
export const checkSystemPackages = () => api<PackageStatus>('POST', 'system/packages/system/check');
/** Starts a packages.upgrade tools job; follow it at /tools/jobs/<job>. 409 busy: another tools job is running. */
export const startPackageUpgrade = (scope: PackageScope) =>
	api<{ job: string; tool: 'packages.upgrade' }>('POST', 'system/packages/upgrade', { scope });
