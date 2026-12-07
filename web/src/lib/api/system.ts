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

export type ServiceStatus = 'active' | 'inactive' | 'failed' | 'unknown';
export type ServiceAction = 'start' | 'stop' | 'restart' | 'reload';

export type Service = {
	unit: string;
	name: string;
	kind: 'nginx' | 'php-fpm' | 'database';
	status: ServiceStatus;
};

export type LogFile = { id: string; label: string; group: 'nginx' | 'sites' | 'php-fpm' | 'database' };

export const GROUP_LABEL: Record<LogFile['group'], string> = {
	nginx: 'nginx',
	sites: 'Sites',
	'php-fpm': 'PHP-FPM',
	database: 'Database'
};

export const STATUS_LABEL: Record<ServiceStatus, string> = { active: 'Active', inactive: 'Inactive', failed: 'Failed', unknown: 'Unknown' };

// Mirrors helper.MaxTailLines; the API clamps anything larger.
export const LINE_CHOICES = [100, 200, 500, 1000];
export const MAX_BUFFER = 2000; // lines kept in the viewer while following
// Mirrors helper.MaxQueryLen.
export const MAX_QUERY = 100;

export const pct = (used: number, total: number) => (total > 0 ? Math.min(100, (used / total) * 100) : 0);

export function bytes(n: number): string {
	const units = ['B', 'KB', 'MB', 'GB', 'TB'];
	let i = 0;
	while (n >= 1024 && i < units.length - 1) {
		n /= 1024;
		i++;
	}
	return `${n >= 100 || i === 0 ? n.toFixed(0) : n.toFixed(1)} ${units[i]}`;
}

export function uptime(seconds: number): string {
	const d = Math.floor(seconds / 86400);
	const h = Math.floor((seconds % 86400) / 3600);
	const m = Math.floor((seconds % 3600) / 60);
	return d > 0 ? `${d}d ${h}h` : h > 0 ? `${h}h ${m}m` : `${m}m`;
}

export const getMetrics = (f: typeof fetch = fetch) => api<Metrics>('GET', 'system/metrics', undefined, f);
export const getEnv = (f: typeof fetch = fetch) => api<Env>('GET', 'system/env', undefined, f);
export const listServices = (f: typeof fetch = fetch) => api<Service[]>('GET', 'services', undefined, f);
export const serviceAction = (unit: string, action: ServiceAction, f: typeof fetch = fetch) =>
	api<void>('POST', `services/${encodeURIComponent(unit)}/${action}`, undefined, f);
export const listLogs = (f: typeof fetch = fetch) => api<LogFile[]>('GET', 'logs', undefined, f);
export const tailLog = (file: string, query: string, f: typeof fetch = fetch) =>
	api<{ lines: string[] }>('GET', `logs/${encodeURIComponent(file)}?${query}`, undefined, f);
export const search = (q: string, f: typeof fetch = fetch) =>
	api<SearchHit[]>('GET', `search?q=${encodeURIComponent(q)}`, undefined, f);
