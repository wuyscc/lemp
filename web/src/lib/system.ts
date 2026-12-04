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
export const STATUS_DOT: Record<ServiceStatus, string> = {
	active: 'bg-ok',
	inactive: 'bg-muted-foreground',
	failed: 'bg-destructive',
	unknown: 'bg-muted-foreground'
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
