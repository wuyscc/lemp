import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let mod;
let ApiError;

before(async () => {
	server = await createServer({
		server: { middlewareMode: true, ws: false },
		appType: 'custom'
	});
	mod = await server.ssrLoadModule('/src/lib/clamav-settings.ts');
	({ ApiError } = await server.ssrLoadModule('/src/lib/api/client.ts'));
});

after(async () => {
	await server?.close();
});

function deferred() {
	let resolve;
	let reject;
	const promise = new Promise((res, rej) => {
		resolve = res;
		reject = rej;
	});
	return { promise, resolve, reject };
}

function createFakeInterval() {
	let nextId = 1;
	const intervals = new Map();
	return {
		setInterval(fn, ms) {
			const id = nextId++;
			intervals.set(id, { fn, ms });
			return id;
		},
		clearInterval(id) {
			intervals.delete(id);
		},
		activeCount() {
			return intervals.size;
		},
		delays() {
			return [...intervals.values()].map((e) => e.ms);
		},
		async tick() {
			for (const entry of [...intervals.values()]) {
				entry.fn();
			}
			for (let i = 0; i < 6; i++) await Promise.resolve();
		}
	};
}

function makeStatus(overrides = {}) {
	return {
		installed: true,
		version: 'ClamAV 1.4.1/27488/Sun Dec 15 09:00:00 2026',
		config: {
			daily: true,
			hour: 3,
			minute: 15,
			times: [{ hour: 3, minute: 15 }],
			interserver: true,
			lmd: false
		},
		feeds: [
			{ id: 'talos', enabled: true, status: 'current', signed: true, updated_at: '2026-12-15T09:00:00Z' },
			{ id: 'interserver', enabled: true, status: 'stale', signed: false, error: 'mirror unreachable' },
			{ id: 'lmd', enabled: false, status: 'disabled', signed: false }
		],
		reports: [],
		jobs: [],
		scan_running: false,
		update_running: false,
		install_running: false,
		...overrides
	};
}

test('3s polling loop enforces re-entrancy guard, stops when idle, and cancels on dispose', async () => {
	const clock = createFakeInterval();
	let pollCalls = 0;
	const firstPoll = deferred();
	const secondPoll = deferred();

	const runningStatus = makeStatus({
		jobs: [{ id: 'job-1', kind: 'scan', state: 'running', at: '2026-12-15T10:00:00Z' }],
		scan_running: true
	});
	const completedStatus = makeStatus({
		jobs: [{ id: 'job-1', kind: 'scan', state: 'completed', at: '2026-12-15T10:01:00Z' }],
		scan_running: false
	});

	const controller = mod.createClamAVSettingsController({
		initial: runningStatus,
		setInterval: clock.setInterval,
		clearInterval: clock.clearInterval,
		getStatus: async () => {
			pollCalls++;
			if (pollCalls === 1) return firstPoll.promise;
			return secondPoll.promise;
		}
	});

	assert.equal(controller.state.running, true);
	assert.equal(controller.state.scanRunning, true);
	assert.deepEqual(clock.delays(), [3000]);

	// First tick starts poll 1; second tick while poll 1 is pending is skipped by re-entrancy guard
	await clock.tick();
	await clock.tick();
	assert.equal(pollCalls, 1);

	firstPoll.resolve(runningStatus);
	for (let i = 0; i < 6; i++) await Promise.resolve();
	assert.equal(clock.activeCount(), 1);

	// Next tick completes the job and stops polling automatically
	await clock.tick();
	assert.equal(pollCalls, 2);
	secondPoll.resolve(completedStatus);
	for (let i = 0; i < 6; i++) await Promise.resolve();
	assert.equal(controller.state.running, false);
	assert.equal(clock.activeCount(), 0);

	// Dispose cancels active interval and ignores late in-flight poll response
	const latePoll = deferred();
	const c2 = mod.createClamAVSettingsController({
		initial: runningStatus,
		setInterval: clock.setInterval,
		clearInterval: clock.clearInterval,
		getStatus: async () => latePoll.promise
	});
	assert.equal(clock.activeCount(), 1);
	await clock.tick();
	c2.dispose();
	assert.equal(clock.activeCount(), 0);
	latePoll.resolve(completedStatus);
	for (let i = 0; i < 6; i++) await Promise.resolve();
	assert.equal(c2.state.running, true);
});

test('multi-time schedule editing respects maxScanTimes, minimum 1 time, and changed detection', () => {
	const controller = mod.createClamAVSettingsController({
		initial: makeStatus({
			config: { daily: true, hour: 2, minute: 30, interserver: false, lmd: false }
		})
	});

	assert.deepEqual(controller.state.times, [{ hour: 2, minute: 30 }]);
	assert.equal(controller.state.changed, false);

	// Cannot remove the last remaining time
	assert.equal(controller.removeTime(0), false);
	assert.equal(controller.state.times.length, 1);

	// Add time wraps +12h
	assert.equal(controller.addTime(), true);
	assert.deepEqual(controller.state.times, [
		{ hour: 2, minute: 30 },
		{ hour: 14, minute: 30 }
	]);
	assert.equal(controller.state.changed, true);

	// Edit hour/minute
	controller.setTimeHour(1, 18);
	controller.setTimeMinute(1, 45);
	assert.deepEqual(controller.state.times[1], { hour: 18, minute: 45 });

	// Fill up to maxScanTimes (12)
	while (controller.state.times.length < mod.maxScanTimes) {
		assert.equal(controller.addTime(), true);
	}
	assert.equal(controller.state.times.length, mod.maxScanTimes);
	assert.equal(controller.addTime(), false);

	// Remove all added times back to original -> changed becomes false
	while (controller.state.times.length > 1) {
		assert.equal(controller.removeTime(1), true);
	}
	assert.equal(controller.state.changed, false);
});

test('save sends primary time + times array and surfaces errors', async () => {
	const savedBodies = [];
	const controller = mod.createClamAVSettingsController({
		initial: makeStatus(),
		saveConfig: async (body) => {
			savedBodies.push(body);
			return makeStatus({ config: body });
		}
	});

	// No-op when unchanged
	assert.equal(await controller.save(), false);
	assert.equal(savedBodies.length, 0);

	controller.addTime();
	controller.setLmd(true);
	assert.equal(await controller.save(), true);
	assert.deepEqual(savedBodies, [
		{
			daily: true,
			hour: 3,
			minute: 15,
			times: [
				{ hour: 3, minute: 15 },
				{ hour: 15, minute: 15 }
			],
			interserver: true,
			lmd: true
		}
	]);
	assert.equal(controller.state.changed, false);

	// Error handling
	const failing = mod.createClamAVSettingsController({
		initial: makeStatus(),
		saveConfig: async () => {
			throw new ApiError(400, 'invalid', 'Invalid scan schedule');
		}
	});
	failing.setDaily(false);
	assert.equal(await failing.save(), false);
	assert.equal(failing.state.error, 'Invalid scan schedule');
	assert.equal(failing.state.busy, false);
});

test('dispatch handles install, update, scan, navigation, running guard, and errors', async () => {
	const calls = [];
	const navs = [];
	const controller = mod.createClamAVSettingsController({
		initial: makeStatus(),
		startInstall: async () => {
			calls.push('install');
			return { job: 'j-install' };
		},
		startUpdate: async () => {
			calls.push('update');
			return { job: 'j-update' };
		},
		startScan: async (domain) => {
			calls.push(`scan:${domain}`);
			return { job: 'j-scan' };
		},
		navigate: async (href) => {
			navs.push(href);
		}
	});

	assert.equal(await controller.dispatch('install'), 'j-install');
	assert.equal(await controller.dispatch('update'), 'j-update');
	controller.setPickedDomain('example.com');
	assert.equal(await controller.dispatch('scan'), 'j-scan');

	assert.deepEqual(calls, ['install', 'update', 'scan:example.com']);
	assert.deepEqual(navs, [
		'/tools/jobs/j-install?source=clamav',
		'/tools/jobs/j-update?source=clamav',
		'/tools/jobs/j-scan?source=clamav'
	]);

	// Blocked when a job is already running
	const clock = createFakeInterval();
	const busyController = mod.createClamAVSettingsController({
		initial: makeStatus({
			jobs: [{ id: 'j-1', kind: 'update', state: 'running' }]
		}),
		setInterval: clock.setInterval,
		clearInterval: clock.clearInterval,
		startScan: async () => {
			throw new Error('should not be called');
		}
	});
	assert.equal(await busyController.dispatch('scan'), null);
	busyController.dispose();

	// Error surfaces message
	const errController = mod.createClamAVSettingsController({
		initial: makeStatus(),
		startUpdate: async () => {
			throw new ApiError(500, 'internal', 'freshclam failed');
		}
	});
	assert.equal(await errController.dispatch('update'), null);
	assert.equal(errController.state.error, 'freshclam failed');
	assert.equal(errController.state.busy, false);
});

test('feed and job status helpers format labels, dots, and version', () => {
	assert.equal(mod.jobDotClass('completed'), 'bg-ok');
	assert.equal(mod.jobDotClass('running'), 'bg-primary motion-safe:animate-pulse');
	assert.equal(mod.jobDotClass('failed'), 'bg-destructive');
	assert.equal(mod.jobDotClass('interrupted'), 'bg-destructive');

	assert.equal(mod.feedDotClass('current', false), 'bg-muted-foreground/50');
	assert.equal(mod.feedDotClass('current', true, 'boom'), 'bg-destructive');
	assert.equal(mod.feedDotClass('current', true), 'bg-ok');
	assert.equal(mod.feedDotClass('stale', true), 'bg-amber-500');

	assert.equal(mod.feedStatusLabel({ enabled: false, status: 'current' }), 'Disabled');
	assert.equal(mod.feedStatusLabel({ enabled: true, status: 'stale', error: 'err' }), 'Update failed');
	assert.equal(mod.feedStatusLabel({ enabled: true, status: 'current' }), 'current');

	assert.equal(mod.clamavVersionLabel('ClamAV 1.4.1/27488/Sun'), 'ClamAV 1.4.1');
	assert.equal(mod.clamavVersionLabel(''), 'ClamAV installed');
	assert.equal(mod.pad2(4), '04');
	assert.equal(mod.sameTimes([{ hour: 3, minute: 0 }], [{ hour: 3, minute: 0 }]), true);
	assert.equal(mod.sameTimes([{ hour: 3, minute: 0 }], [{ hour: 4, minute: 0 }]), false);
});
