import type { RunStatus } from '#lib/api/backups.js';
import type { CertStatus } from '#lib/api/certs.js';
import type { CheckStatus } from '#lib/api/monitoring.js';
import type { ServiceStatus } from '#lib/api/system.js';

export const SERVICE_STATUS_DOT: Record<ServiceStatus, string> = {
	active: 'bg-ok',
	inactive: 'bg-muted-foreground',
	failed: 'bg-destructive',
	unknown: 'bg-muted-foreground',
	on_demand: 'bg-muted-foreground'
};

export const CERT_STATUS_DOT: Record<CertStatus, string> = {
	valid: 'bg-ok',
	expiring: 'bg-primary',
	expired: 'bg-destructive'
};

export const MONITOR_STATUS_DOT: Record<CheckStatus, string> = {
	ok: 'bg-ok',
	failing: 'bg-destructive',
	unknown: 'bg-muted-foreground'
};

export const RUN_STATUS_DOT: Record<RunStatus, string> = {
	running: 'bg-primary',
	ok: 'bg-ok',
	failed: 'bg-destructive'
};

export const auditStatusDot = (status: number) =>
	status >= 500 ? 'bg-destructive' : status >= 400 ? 'bg-primary' : 'bg-ok';
