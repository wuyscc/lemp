import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let watcher;
let apiClient;

before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	watcher = await server.ssrLoadModule('/src/lib/site-https-watcher.ts');
	apiClient = await server.ssrLoadModule('/src/lib/api/client.ts');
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
			await flushMicrotasks();
			return true;
		}
	};
}

async function flushMicrotasks() {
	for (let i = 0; i < 6; i++) {
		await Promise.resolve();
	}
}

test('createSiteHTTPSWatcher polls pending states and invokes onReady once ready', async () => {
	const clock = createFakeClock();
	const responses = [
		{ state: 'queued', certificate: null, can_activate: false },
		{ state: 'issuing', certificate: null, can_activate: false },
		{ state: 'ready', certificate: { domain: 'example.com' }, can_activate: false }
	];
	const updates = [];
	let readyCalls = 0;

	const w = watcher.createSiteHTTPSWatcher({
		fetchHTTPS: async () => responses.shift(),
		onUpdate: (tls) => updates.push(tls.state),
		onReady: () => {
			readyCalls++;
		},
		pollIntervalMs: 2000,
		setTimeout: clock.setTimeout,
		clearTimeout: clock.clearTimeout
	});

	w.start();
	await flushMicrotasks();
	assert.deepEqual(updates, ['queued']);
	assert.deepEqual(clock.pending(), [2000]);
	assert.equal(readyCalls, 0);

	await clock.flushNext();
	assert.deepEqual(updates, ['queued', 'issuing']);
	assert.deepEqual(clock.pending(), [2000]);
	assert.equal(readyCalls, 0);

	await clock.flushNext();
	assert.deepEqual(updates, ['queued', 'issuing', 'ready']);
	assert.deepEqual(clock.pending(), []);
	assert.equal(readyCalls, 1);
	assert.equal(w.getState().polling, false);
});

test('createToolHTTPSWatcher chains getToolSite -> getToolHTTPS and surfaces bounded retry errors', async () => {
	const clock = createFakeClock();
	let siteCalls = 0;
	let httpsCalls = 0;
	const sites = [];
	const setups = [];
	let readyCount = 0;

	const w = watcher.createToolHTTPSWatcher({
		fetchSite: async () => {
			siteCalls++;
			if (siteCalls === 1) return { site_id: 1, state: 'pending' };
			return { site_id: 1, state: 'ready' };
		},
		fetchHTTPS: async () => {
			httpsCalls++;
			if (httpsCalls === 1) return { site_id: 1, state: 'issuing' };
			if (httpsCalls === 2) throw new apiClient.ApiError(503, 'unavailable', 'temporary error', []);
			return { site_id: 1, state: 'ready' };
		},
		onSite: (s) => sites.push(s?.state ?? null),
		onHTTPS: (h) => setups.push(h?.state ?? null),
		onReady: () => {
			readyCount++;
		},
		pollIntervalMs: 2000,
		retryIntervalMs: 4000,
		maxRetries: 2,
		setTimeout: clock.setTimeout,
		clearTimeout: clock.clearTimeout
	});

	w.start();
	await flushMicrotasks();
	assert.deepEqual(sites, ['pending']);
	assert.equal(httpsCalls, 0);
	assert.deepEqual(clock.pending(), [2000]);

	await clock.flushNext();
	assert.deepEqual(sites, ['pending', 'ready']);
	assert.deepEqual(setups, ['issuing']);
	assert.deepEqual(clock.pending(), [2000]);

	// Transient error on fetchHTTPS schedules a 4000ms retry.
	await clock.flushNext();
	assert.equal(w.getState().retries, 1);
	assert.equal(w.getState().error, '');
	assert.deepEqual(clock.pending(), [4000]);

	// Next attempt succeeds and reaches ready.
	await clock.flushNext();
	assert.deepEqual(setups, ['issuing', 'ready']);
	assert.equal(readyCount, 1);
	assert.equal(w.getState().polling, false);
	assert.equal(w.getState().retries, 0);
});

test('createToolHTTPSWatcher stops and surfaces error after exhausting maxRetries', async () => {
	const clock = createFakeClock();
	let calls = 0;
	const errors = [];

	const w = watcher.createToolHTTPSWatcher({
		fetchSite: async () => {
			calls++;
			throw new apiClient.ApiError(500, 'server_error', 'backend down', []);
		},
		fetchHTTPS: async () => null,
		onSite: () => {},
		onHTTPS: () => {},
		onError: (msg) => errors.push(msg),
		retryIntervalMs: 4000,
		maxRetries: 2,
		setTimeout: clock.setTimeout,
		clearTimeout: clock.clearTimeout
	});

	w.start();
	await flushMicrotasks();
	assert.equal(calls, 1);
	assert.equal(w.getState().retries, 1);
	assert.deepEqual(clock.pending(), [4000]);

	await clock.flushNext();
	assert.equal(calls, 2);
	assert.equal(w.getState().retries, 2);
	assert.deepEqual(clock.pending(), [4000]);

	await clock.flushNext();
	assert.equal(calls, 3);
	assert.equal(w.getState().polling, false);
	assert.equal(w.getState().error, 'backend down');
	assert.deepEqual(errors, ['backend down']);
	assert.deepEqual(clock.pending(), []);
});

test('generation cancellation ignores stale in-flight responses on cancel or restart', async () => {
	const clock = createFakeClock();
	let resolveFirst;
	let resolveSecond;
	let attempt = 0;
	const updates = [];

	const w = watcher.createSiteHTTPSWatcher({
		fetchHTTPS: () => {
			attempt++;
			if (attempt === 1) return new Promise((r) => (resolveFirst = r));
			return new Promise((r) => (resolveSecond = r));
		},
		onUpdate: (tls) => updates.push(tls.state),
		setTimeout: clock.setTimeout,
		clearTimeout: clock.clearTimeout
	});

	w.start();
	// Restart before first resolves.
	w.start();
	resolveFirst({ state: 'failed', certificate: null, can_activate: false });
	await flushMicrotasks();
	assert.deepEqual(updates, []);

	resolveSecond({ state: 'idle', certificate: null, can_activate: false });
	await flushMicrotasks();
	assert.deepEqual(updates, ['idle']);

	// Cancel stops further updates.
	w.cancel();
	assert.equal(w.getState().polling, false);
});
