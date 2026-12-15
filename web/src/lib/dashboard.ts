import { failedJobs, listBackupJobs, type BackupJob } from '#lib/api/backups.js';
import { listCerts, type Cert } from '#lib/api/certs.js';
import {
	getMonitoringStatus,
	type Check as MonitoringCheck,
	type Incident,
	type MonitoringStatus
} from '#lib/api/monitoring.js';
import { listAudit, type AuditEntry } from '#lib/api/security.js';
import { listSites, type Site } from '#lib/api/sites.js';
import {
	getEnv,
	getMetrics,
	getPackageStatus,
	getSystemPackageStatus,
	listServices,
	type Env,
	type Metrics,
	type PackageStatus,
	type Service
} from '#lib/api/system.js';
import { pct } from '#lib/format.js';
import { dashboardUpdates } from '#lib/package-updates.js';

export type DashboardUpdateSummary = ReturnType<typeof dashboardUpdates>;

export type Check<T> = { value: T | null; failed: boolean };

export type PackageChecks = {
	lemp: PackageStatus | null;
	system: PackageStatus | null;
};

export type DashboardData = {
	env: Check<Env>;
	metrics: Check<Metrics>;
	services: Check<Service[]>;
	sites: Check<Site[]>;
	certs: Check<Cert[]>;
	audit: Check<AuditEntry[]>;
	backupJobs: Check<BackupJob[]>;
	monitoring: Check<MonitoringStatus>;
	packages: Check<PackageChecks>;
};

export type DashboardKey = keyof DashboardData;

export const ATTENTION_CHECKS = [
	{ key: 'monitoring', label: 'Monitoring', href: '/monitoring' },
	{ key: 'services', label: 'Services', href: '/services' },
	{ key: 'certs', label: 'Certificates', href: '/certificates' },
	{ key: 'backupJobs', label: 'Backups', href: '/backups' }
] as const;

export type AttentionCheckItem = (typeof ATTENTION_CHECKS)[number];

export type DashboardUser = { totp_enabled: boolean } | null | undefined;

export type DashboardSummary = {
	packageLine: DashboardUpdateSummary | null;
	incidents: Incident[];
	failingChecks: MonitoringCheck[];
	unknownChecks: boolean;
	failedBackups: BackupJob[];
	lapsing: Cert[];
	expired: number;
	expiring: number;
	failedServices: Service[];
	noTotp: boolean;
	unavailable: AttentionCheckItem[];
	monitoringOff: boolean;
	monitoringStarting: boolean;
	resourcesUnavailable: boolean;
	checking: boolean;
	attention: number;
	displayedAttention: number;
	healthy: boolean;
	memPct: number | undefined;
	diskPct: number | undefined;
	connectionStatus: 'unavailable' | 'connected' | 'checking';
};

export function createDashboardData(): DashboardData {
	return {
		env: { value: null, failed: false },
		metrics: { value: null, failed: false },
		services: { value: null, failed: false },
		sites: { value: null, failed: false },
		certs: { value: null, failed: false },
		audit: { value: null, failed: false },
		backupJobs: { value: null, failed: false },
		monitoring: { value: null, failed: false },
		packages: { value: null, failed: false }
	};
}

/**
 * Computes attention items, incident/check deduplication, unavailable sections,
 * monitoring states, and overall checking/health status from the 9 dashboard slots.
 */
export function summarizeDashboard(data: DashboardData, user: DashboardUser): DashboardSummary {
	const env = data.env.value;
	const metrics = data.metrics.value;
	const services = data.services.value;
	const certs = data.certs.value;
	const backupJobs = data.backupJobs.value;
	const monitoring = data.monitoring;

	const packageLine = data.packages.value
		? dashboardUpdates(data.packages.value.lemp, data.packages.value.system)
		: null;

	const incidents = monitoring.failed ? [] : monitoring.value?.open_incidents ?? [];
	const incidentKeys = new Set(incidents.map((incident) => incident.key));
	const monitoringChecks = monitoring.failed ? [] : monitoring.value?.checks ?? [];
	const failingChecks = monitoringChecks.filter(
		(check) => check.status === 'failing' && !incidentKeys.has(check.key)
	);
	const unknownChecks = monitoringChecks.some((check) => check.status === 'unknown');

	const failedBackups = data.backupJobs.failed ? [] : failedJobs(backupJobs ?? []);
	const lapsing = data.certs.failed ? [] : (certs ?? []).filter((c) => c.status !== 'valid');
	const expired = lapsing.filter((c) => c.status === 'expired').length;
	const expiring = lapsing.length - expired;
	const failedServices = data.services.failed
		? []
		: (services ?? []).filter((s) => s.status === 'failed' || s.status === 'unknown');
	const noTotp = user != null && !user.totp_enabled;

	const unavailable = ATTENTION_CHECKS.filter(({ key }) => data[key].failed);
	const monitoringOff = !monitoring.failed && monitoring.value?.enabled === false;
	const monitoringStarting =
		!monitoring.failed && !!monitoring.value?.enabled && !monitoring.value.last_run;
	const resourcesUnavailable = data.env.failed || data.metrics.failed;
	const checking =
		ATTENTION_CHECKS.some(({ key }) => data[key].value === null && !data[key].failed) ||
		monitoringStarting ||
		(!env && !data.env.failed) ||
		(!metrics && !data.metrics.failed);

	const attention =
		incidents.length +
		failingChecks.length +
		lapsing.length +
		failedBackups.length +
		failedServices.length +
		Number(noTotp);
	const displayedAttention =
		attention +
		unavailable.length +
		Number(resourcesUnavailable) +
		Number(monitoringOff) +
		Number(unknownChecks);
	const healthy = !checking && displayedAttention === 0;

	const memPct = metrics?.mem ? pct(metrics.mem.used, metrics.mem.total) : undefined;
	const diskPct = metrics?.disk ? pct(metrics.disk.used, metrics.disk.total) : undefined;
	const connectionStatus = resourcesUnavailable
		? 'unavailable'
		: env && metrics
			? 'connected'
			: 'checking';

	return {
		packageLine,
		incidents,
		failingChecks,
		unknownChecks,
		failedBackups,
		lapsing,
		expired,
		expiring,
		failedServices,
		noTotp,
		unavailable,
		monitoringOff,
		monitoringStarting,
		resourcesUnavailable,
		checking,
		attention,
		displayedAttention,
		healthy,
		memPct,
		diskPct,
		connectionStatus
	};
}

export type PageResult<T> = { data: T[]; meta: { total_pages: number } };

/** Collects all pages from a 1-indexed paginated endpoint starting with page 1. */
export async function allPages<T>(request: (page: number) => Promise<PageResult<T>>): Promise<T[]> {
	const first = await request(1);
	const remaining = await Promise.all(
		Array.from({ length: Math.max(0, first.meta.total_pages - 1) }, (_, i) => request(i + 2))
	);
	return [first, ...remaining].flatMap((result) => result.data);
}

export type DashboardFetchers = {
	getEnv: () => Promise<Env>;
	getMetrics: () => Promise<Metrics>;
	listServices: () => Promise<Service[]>;
	listSites: (query: string) => Promise<{ data: Site[] }>;
	listCerts: (query: string) => Promise<PageResult<Cert>>;
	listAudit: (query: string) => Promise<{ data: AuditEntry[] }>;
	listBackupJobs: (query: string) => Promise<PageResult<BackupJob>>;
	getMonitoringStatus: () => Promise<MonitoringStatus>;
	getPackageStatus: () => Promise<PackageStatus>;
	getSystemPackageStatus: () => Promise<PackageStatus>;
};

export type DashboardTimerId = unknown;

export type DashboardTimers = {
	setInterval: (fn: () => void, ms: number) => DashboardTimerId;
	clearInterval: (id: DashboardTimerId) => void;
};

export type DashboardControllerDeps = {
	data?: DashboardData;
	fetchers?: Partial<DashboardFetchers>;
	timers?: DashboardTimers;
	isHidden?: () => boolean;
	pollIntervalMs?: number;
};

const defaultFetchers: DashboardFetchers = {
	getEnv: () => getEnv(),
	getMetrics: () => getMetrics(),
	listServices: () => listServices(),
	listSites: (query) => listSites(query),
	listCerts: (query) => listCerts(query),
	listAudit: (query) => listAudit(query),
	listBackupJobs: (query) => listBackupJobs(query),
	getMonitoringStatus: () => getMonitoringStatus(),
	getPackageStatus: () => getPackageStatus(),
	getSystemPackageStatus: () => getSystemPackageStatus()
};

const defaultTimers: DashboardTimers = {
	setInterval: (fn, ms) => globalThis.setInterval(fn, ms),
	clearInterval: (id) => globalThis.clearInterval(id as ReturnType<typeof setInterval>)
};

const defaultIsHidden = () => typeof document !== 'undefined' && document.hidden;

export type DashboardController = {
	data: DashboardData;
	requests: Record<DashboardKey, () => Promise<void>>;
	loadAll: () => Promise<void[]>;
	poll: () => void;
	start: () => () => void;
	isBusy: (key: DashboardKey) => boolean;
};

/**
 * Creates a headless dashboard controller managing the 9 Check<T> slots,
 * per-key in-flight deduplication, multi-page collection, and visibility-gated polling.
 */
export function createDashboardController(deps: DashboardControllerDeps = {}): DashboardController {
	const data = deps.data ?? createDashboardData();
	const fetchers: DashboardFetchers = { ...defaultFetchers, ...deps.fetchers };
	const timers = deps.timers ?? defaultTimers;
	const isHidden = deps.isHidden ?? defaultIsHidden;
	const pollIntervalMs = deps.pollIntervalMs ?? 5000;
	const busy = new Set<DashboardKey>();

	async function load<K extends DashboardKey>(
		key: K,
		request: () => Promise<NonNullable<DashboardData[K]['value']>>
	): Promise<void> {
		if (busy.has(key)) return;
		busy.add(key);
		const check = data[key] as Check<NonNullable<DashboardData[K]['value']>>;
		try {
			check.value = await request();
			check.failed = false;
		} catch {
			check.failed = true;
		} finally {
			busy.delete(key);
		}
	}

	const requests: Record<DashboardKey, () => Promise<void>> = {
		env: () => load('env', () => fetchers.getEnv()),
		metrics: () => load('metrics', () => fetchers.getMetrics()),
		services: () => load('services', () => fetchers.listServices()),
		sites: () => load('sites', async () => (await fetchers.listSites('sort=domain&per_page=8')).data),
		certs: () =>
			load('certs', () => allPages((page) => fetchers.listCerts(`sort=not_after&per_page=100&page=${page}`))),
		audit: () => load('audit', async () => (await fetchers.listAudit('sort=-ts&per_page=8')).data),
		backupJobs: () =>
			load('backupJobs', () => allPages((page) => fetchers.listBackupJobs(`per_page=100&page=${page}`))),
		monitoring: () => load('monitoring', () => fetchers.getMonitoringStatus()),
		packages: () =>
			load('packages', async () => {
				const [lemp, system] = await Promise.all([
					fetchers.getPackageStatus().catch(() => null),
					fetchers.getSystemPackageStatus().catch(() => null)
				]);
				if (!lemp && !system) throw new Error('package status unavailable');
				return { lemp, system };
			})
	};

	function loadAll(): Promise<void[]> {
		return Promise.all(Object.values(requests).map((request) => request()));
	}

	function poll(): void {
		if (isHidden()) return;
		void requests.metrics();
		void requests.services();
		void requests.monitoring();
	}

	function start(): () => void {
		void loadAll();
		const timer = timers.setInterval(poll, pollIntervalMs);
		return () => {
			timers.clearInterval(timer);
		};
	}

	return {
		data,
		requests,
		loadAll,
		poll,
		start,
		isBusy: (key) => busy.has(key)
	};
}
