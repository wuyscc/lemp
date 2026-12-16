import type { LogFile, ServiceStatus } from '#lib/api/system.js';

export const GROUP_LABEL: Record<LogFile['group'], string> = {
	nginx: 'nginx',
	sites: 'Sites',
	'php-fpm': 'PHP-FPM',
	database: 'Database'
};

export const STATUS_LABEL: Record<ServiceStatus, string> = {
	active: 'Active',
	inactive: 'Inactive',
	failed: 'Failed',
	unknown: 'Unknown',
	on_demand: 'On demand'
};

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
