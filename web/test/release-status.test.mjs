import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let mod;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	mod = await server.ssrLoadModule('/src/lib/release-status.ts');
});
after(async () => {
	await server?.close();
});

const base = { current: 'v0.12.0', check_failed: false, server_time: '2026-01-01T00:00:00Z' };

test('an available update leads with the latest version', () => {
	assert.deepEqual(mod.releaseHeadline({ ...base, status: 'update_available', latest: '0.13.0' }, false), { tone: 'update', text: 'v0.13.0 available' });
	assert.equal(mod.releaseHeadline({ ...base, status: 'update_available', latest: 'v0.13.0' }, true).text, 'v0.13.0 available');
});

test('up to date, failed and unknown states', () => {
	assert.deepEqual(mod.releaseHeadline({ ...base, status: 'up_to_date' }, false), { tone: 'ok', text: 'Up to date' });
	assert.deepEqual(mod.releaseHeadline({ ...base, status: 'up_to_date' }, true), { tone: 'error', text: 'Could not check' });
	assert.equal(mod.releaseHeadline(undefined, false).text, 'Not checked yet');
	assert.equal(mod.releaseHeadline({ ...base, status: 'development' }, false).text, 'Development build');
});

test('ahead and an update with no latest version', () => {
	assert.deepEqual(mod.releaseHeadline({ ...base, status: 'ahead' }, false), { tone: 'neutral', text: 'Running a newer version' });
	assert.deepEqual(mod.releaseHeadline({ ...base, status: 'update_available', latest: '' }, false), { tone: 'update', text: 'Update available' });
	assert.equal(mod.releaseHeadline({ ...base, status: 'update_available' }, false).text, 'Update available');
});

test('serverNow follows the server clock and tolerates a missing time', () => {
	const server = '2026-01-01T00:00:00Z';
	const t = Date.parse(server);
	assert.equal(mod.serverNow(server, 5_000_000, 5_060_000), t + 60_000);
	assert.equal(mod.serverNow(undefined, 1, 99), 99);
	assert.equal(mod.serverNow('bad', 1, 99), 99);
});

test('pollUntilUpdated waits for this release attempt across dropped connections', async () => {
	let calls = 0;
	const outcome = await mod.pollUntilUpdated(
		'v0.16.0',
		async () => {
			calls++;
			if (calls === 1) throw new TypeError('Failed to fetch');
			if (calls === 2) return { version: 'v0.16.0', state: 'running' };
			if (calls === 3) return { version: 'v0.17.0', state: 'completed' };
			return { version: 'v0.16.0', state: 'completed' };
		},
		async () => {},
		5
	);
	assert.deepEqual(outcome, { ok: true, version: 'v0.16.0' });
	assert.equal(calls, 4);
});

test('pollUntilUpdated returns timeout when maxAttempts is exhausted', async () => {
	const outcome = await mod.pollUntilUpdated(
		'v0.16.0',
		async () => ({ version: 'v0.16.0', state: 'running' }),
		async () => {},
		2
	);
	assert.deepEqual(outcome, { ok: false, reason: 'timeout' });
});

test('pollUntilUpdated reports the attempt failure', async () => {
	const outcome = await mod.pollUntilUpdated(
		'v0.16.0',
		async () => ({ version: 'v0.16.0', state: 'failed' }),
		async () => {},
		1
	);
	assert.deepEqual(outcome, { ok: false, reason: 'failed' });
});

function fakeTimers() {
	let nextId = 1;
	const pending = new Map();
	return {
		pending,
		setTimeout(fn, ms) {
			const id = nextId++;
			pending.set(id, { fn, ms });
			return id;
		},
		clearTimeout(id) {
			pending.delete(id);
		},
		async flushNext() {
			const first = pending.entries().next();
			if (first.done) return false;
			const [id, entry] = first.value;
			pending.delete(id);
			await entry.fn();
			return true;
		}
	};
}

test('release scheduler schedules from server timestamps and fires due check', async () => {
	const timers = fakeTimers();
	let now = 1_000_000;
	let hidden = false;
	const checkCalls = [];
	const scheduler = mod.createReleaseScheduler({
		now: () => now,
		isHidden: () => hidden,
		setTimeout: timers.setTimeout,
		clearTimeout: timers.clearTimeout,
		getReleaseStatus: async () => ({
			...base,
			status: 'up_to_date',
			checked_at: '2026-01-01T00:00:00Z',
			server_time: '2026-01-01T00:00:00Z',
			next_check_at: '2026-01-01T00:05:00Z'
		}),
		checkRelease: async (mode) => {
			checkCalls.push(mode);
			return {
				...base,
				status: 'update_available',
				latest: 'v0.13.0',
				checked_at: '2026-01-01T00:05:00Z',
				server_time: '2026-01-01T00:05:00Z',
				next_check_at: '2026-01-01T12:05:00Z'
			};
		}
	});

	await scheduler.start();
	assert.equal(scheduler.state.loading, false);
	assert.equal(scheduler.state.failed, false);
	assert.equal(scheduler.state.receivedAt, 1_000_000);
	assert.equal(timers.pending.size, 1);
	assert.equal(timers.pending.values().next().value.ms, 5 * 60 * 1000);

	now += 5 * 60 * 1000;
	await timers.flushNext();
	// Wait for the async check() microtasks to settle
	await new Promise((r) => setTimeout(r, 0));
	assert.deepEqual(checkCalls, ['if_due']);
	assert.equal(scheduler.state.release.status, 'update_available');
	assert.equal(timers.pending.values().next().value.ms, 12 * 60 * 60 * 1000);

	scheduler.stop();
	assert.equal(timers.pending.size, 0);
});

test('release scheduler gates scheduling on visibility and preserves prior checked release on failed check', async () => {
	const timers = fakeTimers();
	let hidden = true;
	const scheduler = mod.createReleaseScheduler({
		now: () => 5000,
		isHidden: () => hidden,
		setTimeout: timers.setTimeout,
		clearTimeout: timers.clearTimeout,
		intervalMs: 60_000,
		getReleaseStatus: async () => ({
			...base,
			status: 'update_available',
			latest: 'v0.13.0',
			checked_at: '2026-01-01T00:00:00Z',
			server_time: '2026-01-01T00:00:00Z',
			next_check_at: '2026-01-01T01:00:00Z'
		}),
		checkRelease: async () => ({
			current: 'v0.12.0',
			check_failed: true,
			server_time: '2026-01-01T00:01:00Z',
			next_check_at: '2026-01-01T00:31:00Z'
		})
	});

	await scheduler.start();
	assert.equal(timers.pending.size, 0, 'does not schedule while document is hidden');

	hidden = false;
	scheduler.schedule();
	assert.equal(timers.pending.size, 1);

	await scheduler.check('force');
	assert.equal(scheduler.state.failed, true);
	assert.equal(scheduler.state.release.latest, 'v0.13.0');
	assert.equal(scheduler.state.release.checked_at, '2026-01-01T00:00:00Z');
	scheduler.stop();
});

test('release scheduler stop ignores in-flight initial load and check errors fall back to intervalMs', async () => {
	const timers = fakeTimers();
	let resolveLoad;
	const stopped = mod.createReleaseScheduler({
		now: () => 1000,
		setTimeout: timers.setTimeout,
		clearTimeout: timers.clearTimeout,
		getReleaseStatus: () => new Promise((r) => { resolveLoad = r; }),
		checkRelease: async () => base
	});
	const startPromise = stopped.start();
	stopped.stop();
	resolveLoad({ ...base, status: 'up_to_date' });
	await startPromise;
	assert.equal(stopped.state.release, undefined);
	assert.equal(timers.pending.size, 0);

	const failing = mod.createReleaseScheduler({
		now: () => 1000,
		setTimeout: timers.setTimeout,
		clearTimeout: timers.clearTimeout,
		intervalMs: 42_000,
		getReleaseStatus: async () => { throw new Error('offline'); },
		checkRelease: async () => { throw new Error('offline'); }
	});
	await failing.start();
	assert.equal(failing.state.loading, false);
	assert.equal(failing.state.failed, true);
	assert.equal(timers.pending.values().next().value.ms, 42_000);
	failing.stop();
});

test('self-update controller loads notes, falls back on error, and guards close/confirm while updating', async () => {
	let resolveUpdate;
	let startCalls = 0;
	let updatedTo = null;
	let failNotes = true;
	const approval = { version: 'v0.13.0', sha256: 'a'.repeat(64) };
	const ctrl = mod.createSelfUpdateController({
		getReleaseNotes: async () => {
			if (failNotes) throw new Error('notes 502');
			return { ...approval, notes: 'Changelog' };
		},
		startSelfUpdate: (selected) => {
			assert.deepEqual(selected, approval);
			startCalls++;
			return new Promise((r) => { resolveUpdate = r; });
		},
		getSelfUpdateStatus: async (id) => {
			assert.equal(id, '0123456789abcdef');
			return { version: approval.version, state: 'completed' };
		},
		wait: async () => {},
		maxAttempts: 2,
		formatError: (e) => `err:${e.message}`,
		onUpdated: (v) => { updatedTo = v; }
	});

	await ctrl.openModal({ latest: 'v0.13.0', release_url: 'https://example.com/r' });
	assert.equal(ctrl.state.open, true);
	assert.equal(ctrl.state.notesLoading, false);
	assert.deepEqual(ctrl.state.notesData, {
		version: 'v0.13.0',
		release_url: 'https://example.com/r',
		notes: '',
		notes_unavailable: true
	});
	await ctrl.confirm();
	assert.equal(startCalls, 0);
	failNotes = false;
	await ctrl.openModal({ latest: 'v0.14.0' });

	const confirmPromise = ctrl.confirm();
	assert.equal(ctrl.state.updating, true);

	// Guarded: cannot close or re-confirm while updating
	ctrl.setOpen(false);
	assert.equal(ctrl.state.open, true);
	await ctrl.confirm();
	assert.equal(startCalls, 1);

	resolveUpdate({ id: '0123456789abcdef', unit: 'meow-update.service', from_version: 'v0.12.0', target_version: 'v0.13.0' });
	await confirmPromise;
	assert.equal(updatedTo, 'v0.13.0');
	assert.equal(ctrl.state.phase, 'restarting');
	assert.equal(ctrl.state.unit, 'meow-update.service');
	assert.equal(ctrl.state.updating, false);
});

test('self-update controller handles start error and polling timeout transitions', async () => {
	let shouldFailStart = true;
	const ctrl = mod.createSelfUpdateController({
		getReleaseNotes: async () => ({ version: 'v0.13.0', sha256: 'a'.repeat(64), notes: 'Changelog' }),
		startSelfUpdate: async () => {
			if (shouldFailStart) throw new Error('busy');
			return { id: '0123456789abcdef', unit: 'meow-update.service', from_version: 'v0.12.0', target_version: 'v0.13.0' };
		},
		getSelfUpdateStatus: async () => ({ version: 'v0.13.0', state: 'running' }),
		wait: async () => {},
		maxAttempts: 2,
		formatError: (e) => `formatted:${e.message}`
	});

	await ctrl.openModal({ latest: 'v0.13.0' });
	assert.equal(ctrl.state.notesData?.notes, 'Changelog');

	await ctrl.confirm();
	assert.equal(ctrl.state.phase, 'confirm');
	assert.equal(ctrl.state.error, 'formatted:busy');
	assert.equal(ctrl.state.updating, false);

	shouldFailStart = false;
	await ctrl.confirm();
	assert.equal(ctrl.state.phase, 'timeout');
	assert.equal(ctrl.state.updating, false);

	// Cannot re-confirm from timeout phase; can close now
	await ctrl.confirm();
	assert.equal(ctrl.state.phase, 'timeout');
	ctrl.setOpen(false);
	assert.equal(ctrl.state.open, false);
});
