import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let mod;

before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	mod = await server.ssrLoadModule('/src/lib/dashboard.ts');
});

after(async () => {
	await server?.close();
});

function healthyData(overrides = {}) {
	const data = mod.createDashboardData();
	data.env.value = { os: 'Debian 12', family: 'debian', db: { engine: 'mariadb', service: 'mariadb' }, php: ['8.3'] };
	data.metrics.value = {
		cpu_percent: 12,
		cores: 4,
		mem: { total: 1000, used: 250, available: 750 },
		swap: { total: 0, used: 0 },
		disk: { path: '/', total: 1000, used: 400, free: 600 },
		load: [0.2, 0.3, 0.4],
		uptime_seconds: 3600
	};
	data.services.value = [{ unit: 'nginx.service', name: 'nginx', kind: 'nginx', status: 'active' }];
	data.sites.value = [];
	data.certs.value = [];
	data.audit.value = [];
	data.backupJobs.value = [];
	data.monitoring.value = {
		enabled: true,
		last_run: '2026-01-01T00:00:00Z',
		channels: 1,
		checks: [{ key: 'disk:/', kind: 'disk', name: 'Disk', status: 'ok', since: '2026-01-01T00:00:00Z', last_checked: '2026-01-01T00:00:00Z', error: '' }],
		open_incidents: [],
		recent_incidents: []
	};
	data.packages.value = { lemp: null, system: null };
	return Object.assign(data, overrides);
}

test('summarizeDashboard deduplicates failing checks already covered by open incidents', () => {
	const data = healthyData();
	data.monitoring.value = {
		enabled: true,
		last_run: '2026-01-01T00:00:00Z',
		channels: 1,
		open_incidents: [
			{ id: 1, key: 'service:nginx', message: 'nginx is down', opened_at: '2026-01-01T00:00:00Z', closed_at: null }
		],
		recent_incidents: [],
		checks: [
			{ key: 'service:nginx', kind: 'service', name: 'nginx', status: 'failing', since: '2026-01-01T00:00:00Z', last_checked: '2026-01-01T00:00:00Z', error: 'inactive' },
			{ key: 'disk:/', kind: 'disk', name: 'Disk /', status: 'failing', since: '2026-01-01T00:00:00Z', last_checked: '2026-01-01T00:00:00Z', error: 'high_usage' },
			{ key: 'cert:a', kind: 'cert', name: 'Cert a', status: 'ok', since: '2026-01-01T00:00:00Z', last_checked: '2026-01-01T00:00:00Z', error: '' }
		]
	};

	const summary = mod.summarizeDashboard(data, { totp_enabled: true });
	assert.equal(summary.incidents.length, 1);
	assert.deepEqual(summary.failingChecks.map((c) => c.key), ['disk:/']);
	assert.equal(summary.attention, 2);
	assert.equal(summary.displayedAttention, 2);
	assert.equal(summary.healthy, false);
});

test('summarizeDashboard handles partial endpoint failures and unavailable sections', () => {
	const data = healthyData();
	data.certs.failed = true;
	data.certs.value = [
		{ domain: 'stale.example', source: 'acme', names: [], issuer: '', serial: '', fingerprint: '', not_before: '', not_after: '', days_left: -1, status: 'expired' }
	];
	data.backupJobs.failed = true;
	data.env.failed = true;
	data.monitoring.value = {
		enabled: false,
		last_run: null,
		channels: 0,
		checks: [{ key: 'site:1', kind: 'site', name: 'Site', status: 'unknown', since: '', last_checked: '', error: '' }],
		open_incidents: [],
		recent_incidents: []
	};

	const summary = mod.summarizeDashboard(data, { totp_enabled: false });
	assert.deepEqual(summary.unavailable.map((u) => u.key), ['certs', 'backupJobs']);
	assert.equal(summary.lapsing.length, 0);
	assert.equal(summary.failedBackups.length, 0);
	assert.equal(summary.resourcesUnavailable, true);
	assert.equal(summary.connectionStatus, 'unavailable');
	assert.equal(summary.monitoringOff, true);
	assert.equal(summary.monitoringStarting, false);
	assert.equal(summary.unknownChecks, true);
	assert.equal(summary.noTotp, true);
	assert.equal(summary.checking, false);
	// attention: noTotp (1); displayedAttention: 1 + 2 unavailable + resourcesUnavailable + monitoringOff + unknownChecks = 6
	assert.equal(summary.attention, 1);
	assert.equal(summary.displayedAttention, 6);
});

test('summarizeDashboard reports checking when initial slots are pending or monitoring is starting', () => {
	const initial = mod.summarizeDashboard(mod.createDashboardData(), null);
	assert.equal(initial.checking, true);
	assert.equal(initial.healthy, false);
	assert.equal(initial.connectionStatus, 'checking');

	const starting = healthyData();
	starting.monitoring.value.last_run = null;
	const startingSummary = mod.summarizeDashboard(starting, { totp_enabled: true });
	assert.equal(startingSummary.monitoringStarting, true);
	assert.equal(startingSummary.checking, true);
	assert.equal(startingSummary.healthy, false);
});

test('allPages and controller aggregate multi-page certs and backup jobs', async () => {
	const direct = await mod.allPages(async (page) => ({
		data: [`p${page}-a`, `p${page}-b`],
		meta: { total_pages: 3 }
	}));
	assert.deepEqual(direct, ['p1-a', 'p1-b', 'p2-a', 'p2-b', 'p3-a', 'p3-b']);

	const certQueries = [];
	const controller = mod.createDashboardController({
		fetchers: {
			listCerts: async (query) => {
				certQueries.push(query);
				const page = Number(new URLSearchParams(query).get('page'));
				return {
					data: [{ domain: `site${page}.example`, status: 'valid', days_left: 30 }],
					meta: { total_pages: 2 }
				};
			},
			listBackupJobs: async (query) => {
				const page = Number(new URLSearchParams(query).get('page'));
				return {
					data: [{ id: page, domain: `b${page}.example`, last_run: null, schedule: '0 2 * * *' }],
					meta: { total_pages: 1 }
				};
			}
		}
	});

	await Promise.all([controller.requests.certs(), controller.requests.backupJobs()]);
	assert.deepEqual(certQueries, [
		'sort=not_after&per_page=100&page=1',
		'sort=not_after&per_page=100&page=2'
	]);
	assert.deepEqual(controller.data.certs.value.map((c) => c.domain), ['site1.example', 'site2.example']);
	assert.equal(controller.data.certs.failed, false);
	assert.deepEqual(controller.data.backupJobs.value.map((j) => j.id), [1]);
});

test('controller deduplicates overlapping polls and gates polling on visibility', async () => {
	let metricsPending = Promise.withResolvers();
	let metricsCalls = 0;
	let servicesCalls = 0;
	let monitoringCalls = 0;
	let hidden = false;
	const intervals = [];
	let cleared = [];

	const controller = mod.createDashboardController({
		isHidden: () => hidden,
		pollIntervalMs: 5000,
		timers: {
			setInterval(fn, ms) {
				const entry = { fn, ms, id: intervals.length + 1 };
				intervals.push(entry);
				return entry.id;
			},
			clearInterval(id) {
				cleared.push(id);
			}
		},
		fetchers: {
			getEnv: async () => ({ os: 'Debian', family: 'debian', db: { engine: 'mariadb', service: 'mariadb' }, php: [] }),
			getMetrics: () => {
				metricsCalls++;
				return metricsPending.promise;
			},
			listServices: async () => {
				servicesCalls++;
				return [];
			},
			listSites: async () => ({ data: [] }),
			listCerts: async () => ({ data: [], meta: { total_pages: 1 } }),
			listAudit: async () => ({ data: [] }),
			listBackupJobs: async () => ({ data: [], meta: { total_pages: 1 } }),
			getMonitoringStatus: async () => {
				monitoringCalls++;
				return { enabled: true, last_run: '2026-01-01T00:00:00Z', channels: 0, checks: [], open_incidents: [], recent_incidents: [] };
			},
			getPackageStatus: async () => ({ scope: 'lemp', pending: 0, checked_at: null }),
			getSystemPackageStatus: async () => {
				throw new Error('system unavailable');
			}
		}
	});

	const stop = controller.start();
	assert.equal(intervals.length, 1);
	assert.equal(intervals[0].ms, 5000);
	assert.equal(controller.isBusy('metrics'), true);
	assert.equal(metricsCalls, 1);

	// Overlapping poll while metrics is still in flight must not start a second metrics request
	intervals[0].fn();
	assert.equal(metricsCalls, 1);

	// Hidden tab skips polling entirely
	hidden = true;
	metricsPending.resolve({ cpu_percent: 5, cores: 2, mem: null, swap: null, disk: null, load: null, uptime_seconds: 10 });
	await Promise.resolve();
	await Promise.resolve();
	assert.equal(controller.isBusy('metrics'), false);

	const servicesBeforeHiddenPoll = servicesCalls;
	const monitoringBeforeHiddenPoll = monitoringCalls;
	intervals[0].fn();
	assert.equal(metricsCalls, 1);
	assert.equal(servicesCalls, servicesBeforeHiddenPoll);
	assert.equal(monitoringCalls, monitoringBeforeHiddenPoll);

	// Visible poll triggers a fresh metrics request once previous one finished
	hidden = false;
	metricsPending = Promise.withResolvers();
	intervals[0].fn();
	assert.equal(metricsCalls, 2);
	metricsPending.resolve({ cpu_percent: 6, cores: 2, mem: null, swap: null, disk: null, load: null, uptime_seconds: 15 });
	await new Promise((r) => setTimeout(r, 0));

	// Partial package status (lemp ok, system failed) succeeds without marking packages failed
	assert.equal(controller.data.packages.failed, false);
	assert.deepEqual(controller.data.packages.value, {
		lemp: { scope: 'lemp', pending: 0, checked_at: null },
		system: null
	});

	stop();
	assert.deepEqual(cleared, [1]);
});
