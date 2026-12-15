import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let createJobConsoleController;
let jobConsoleReference;
let ApiError;

before(async () => {
	server = await createServer({
		server: { middlewareMode: true, ws: false },
		appType: 'custom'
	});
	({ createJobConsoleController, jobConsoleReference } = await server.ssrLoadModule('/src/lib/job-console.ts'));
	({ ApiError } = await server.ssrLoadModule('/src/lib/api/client.ts'));
});

after(async () => {
	await server?.close();
});

function createFakeClock() {
	let nextId = 1;
	const timers = new Map();
	return {
		setTimeout(fn, ms) {
			const id = nextId++;
			timers.set(id, { fn, ms });
			return id;
		},
		clearTimeout(id) {
			timers.delete(id);
		},
		pending() {
			return [...timers.values()].map((t) => t.ms);
		},
		async flushNext() {
			const first = timers.entries().next();
			if (first.done) return false;
			const [id, entry] = first.value;
			timers.delete(id);
			entry.fn();
			for (let i = 0; i < 6; i++) await Promise.resolve();
			return true;
		}
	};
}

test('ClamAV job polling attaches scan reports and never starts the site watcher', async () => {
	const id = '0123456789abcdef';
	const ref = jobConsoleReference(id, 'clamav');
	const reports = [
		{ id: 'report-1', job: id, domain: 'example.org', at: '2026-12-15T00:00:00Z', status: 'clean', finding_count: 0 }
	];
	let siteCalls = 0;
	let httpsCalls = 0;
	const snapshots = [];

	const controller = createJobConsoleController({
		reference: ref,
		pollIntervalMs: 0,
		fetchJob: async (_ref, offset) => {
			if (offset === 0) {
				return {
					id,
					tool: 'security.clamav.scan',
					state: 'running',
					exit_code: -1,
					started_at: '2026-12-15T00:00:00Z',
					finished_at: null,
					output: 'Scanning example.org...\n',
					offset: 0,
					next_offset: 24,
					truncated: false
				};
			}
			return {
				id,
				tool: 'security.clamav.scan',
				state: 'ok',
				exit_code: 0,
				started_at: '2026-12-15T00:00:00Z',
				finished_at: '2026-12-15T00:00:02Z',
				output: 'Done.\n',
				offset: 24,
				next_offset: 30,
				truncated: false,
				reports
			};
		},
		fetchSite: async () => {
			siteCalls++;
			return null;
		},
		fetchHTTPS: async () => {
			httpsCalls++;
			return null;
		},
		onChange: (next) => snapshots.push(next)
	});

	const result = await controller.start(ref);
	assert.equal(result.kind, 'ok');
	assert.equal(controller.state.running, false);
	assert.equal(controller.state.output, 'Scanning example.org...\nDone.\n');
	assert.equal(controller.state.presentation.back.href, '/security?tab=clamav');
	assert.equal(controller.state.presentation.scan, true);
	assert.deepEqual(controller.state.scan?.reports, reports);
	assert.equal(controller.state.followSite, false);
	assert.equal(siteCalls, 0);
	assert.equal(httpsCalls, 0);
	assert.equal(snapshots.at(-1)?.scan?.reports?.length, 1);
});

test('tool job 404 gone hands off to durable site/HTTPS watcher and supports retry', async () => {
	const id = 'fedcba9876543210';
	const ref = jobConsoleReference(id, null);
	const clock = createFakeClock();
	let siteCalls = 0;
	let httpsCalls = 0;

	const controller = createJobConsoleController({
		reference: ref,
		pollIntervalMs: 0,
		watcherPollIntervalMs: 2000,
		watcherRetryIntervalMs: 4000,
		watcherMaxRetries: 1,
		setTimeout: clock.setTimeout,
		clearTimeout: clock.clearTimeout,
		fetchJob: async () => {
			throw new ApiError(404, 'not_found', 'no such job');
		},
		fetchSite: async () => {
			siteCalls++;
			if (siteCalls === 1) return { state: 'pending' };
			return { site_id: 42, state: 'ready' };
		},
		fetchHTTPS: async () => {
			httpsCalls++;
			if (httpsCalls === 1) throw new ApiError(503, 'unavailable', 'temporary error');
			if (httpsCalls === 2) throw new ApiError(500, 'internal', 'still failing');
			return { site_id: 42, state: 'ready' };
		}
	});

	const result = await controller.start(ref);
	for (let i = 0; i < 6; i++) await Promise.resolve();
	assert.deepEqual(result, { kind: 'gone' });
	assert.equal(controller.state.outputExpired, true);
	assert.equal(controller.state.followSite, true);
	assert.equal(controller.state.site?.state, 'pending');
	assert.deepEqual(clock.pending(), [2000]);

	// Second watcher tick: site ready, HTTPS fetch fails once and schedules retry.
	await clock.flushNext();
	assert.equal(controller.state.site?.site_id, 42);
	assert.equal(controller.state.presentation.back.href, '/sites');
	assert.deepEqual(clock.pending(), [4000]);

	// Retry exhausted: error surfaces on state.siteWatcherError.
	await clock.flushNext();
	assert.equal(controller.state.siteWatcherError, 'still failing');
	assert.deepEqual(clock.pending(), []);

	// Manual retry recovers and clears the error once HTTPS is ready.
	controller.retrySiteWatcher();
	for (let i = 0; i < 6; i++) await Promise.resolve();
	assert.equal(controller.state.siteWatcherError, '');
	assert.equal(controller.state.httpsSetup?.state, 'ready');
	assert.equal(controller.state.httpsSetup?.site_id, 42);
});

test('captures one-shot secrets without leaking them onto job status and resets on clear or restart', async () => {
	const id = 'abcdef0123456789';
	const ref = jobConsoleReference(id, 'sites');
	const secrets = [
		{ label: 'Admin username', value: 'admin' },
		{ label: 'Admin password', value: 'hunter2' }
	];

	let run = 0;
	const controller = createJobConsoleController({
		reference: ref,
		pollIntervalMs: 0,
		fetchJob: async () => {
			run++;
			if (run === 1) {
				return {
					id,
					tool: 'wp_install',
					domain: 'example.com',
					state: 'ok',
					exit_code: 0,
					started_at: '2026-12-15T00:00:00Z',
					finished_at: '2026-12-15T00:00:05Z',
					output: 'WordPress installed.\n',
					offset: 0,
					next_offset: 21,
					truncated: false,
					secrets
				};
			}
			return {
				id: 'next-job',
				tool: 'php.install',
				state: 'ok',
				exit_code: 0,
				started_at: '2026-12-15T00:01:00Z',
				finished_at: '2026-12-15T00:01:02Z',
				output: 'PHP installed.\n',
				offset: 0,
				next_offset: 15,
				truncated: false
			};
		},
		fetchSite: async () => ({ site_id: 7, state: 'ready' }),
		fetchHTTPS: async () => ({ site_id: 7, state: 'ready' })
	});

	const first = await controller.start(ref);
	assert.equal(first.kind, 'ok');
	assert.equal('secrets' in controller.state.job, false);
	assert.deepEqual(controller.state.secret, { user: '', password: '', items: secrets });

	controller.setSecret(null);
	assert.equal(controller.state.secret, null);

	// Re-arm secret, then start a new job and verify secret is cleared.
	controller.setSecret({ user: '', password: '', items: secrets });
	await controller.start(jobConsoleReference('next-job', 'php'));
	assert.equal(controller.state.secret, null);
	assert.equal(controller.state.presentation.back.href, '/php');
	controller.cancel();
});
