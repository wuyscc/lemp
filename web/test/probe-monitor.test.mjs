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
	mod = await server.ssrLoadModule('/src/lib/probe-monitor.ts');
	({ ApiError } = await server.ssrLoadModule('/src/lib/api/client.ts'));
});

after(async () => {
	await server?.close();
});

function makeStatus(overrides = {}) {
	return {
		config: {
			mode: 'report',
			reputation: true,
			allow: ['10.0.0.1', '192.168.1.0/24']
		},
		proxy: false,
		findings: [
			{
				id: 'f1',
				site: 'alpha.example',
				address: '203.0.113.10',
				rule: 'wp-login-probe',
				count: 12,
				last_seen: '2026-12-15T10:00:00Z',
				possible_exposure: true,
				dismissed: false,
				sources: ['drop']
			},
			{
				id: 'f2',
				site: 'beta.example',
				address: '198.51.100.20',
				rule: 'env-file-scan',
				count: 3,
				last_seen: '2026-12-15T09:00:00Z',
				possible_exposure: false,
				dismissed: true
			},
			{
				id: 'f3',
				site: 'gamma.example',
				address: '192.0.2.30',
				rule: 'xmlrpc-flood',
				count: 5,
				last_seen: '2026-12-15T08:00:00Z',
				possible_exposure: false,
				dismissed: false
			}
		],
		blocks: [{ address: '203.0.113.10', until: '2026-12-15T11:00:00Z' }],
		uncovered: [],
		feeds: [
			{ name: 'Spamhaus DROP', updated: '2026-12-15T09:30:00Z' },
			{ name: 'SANS DShield', updated: null }
		],
		last_run: '2026-12-15T10:01:00Z',
		error: '',
		more: true,
		...overrides
	};
}

test('ensureLoaded and hydrate initialize form fields without clobbering subsequent edits', async () => {
	let loads = 0;
	const initial = makeStatus();
	const controller = mod.createProbeMonitorController({
		loadStatus: async (offset) => {
			loads++;
			assert.equal(offset, 0);
			return initial;
		}
	});

	assert.equal(controller.state.current, null);
	assert.equal(await controller.ensureLoaded(), true);
	assert.equal(loads, 1);
	assert.equal(controller.state.mode, 'report');
	assert.equal(controller.state.reputation, true);
	assert.equal(controller.state.allow, '10.0.0.1\n192.168.1.0/24');
	assert.equal(controller.state.pageNumber, 1);

	// Already loaded -> ensureLoaded is a no-op
	assert.equal(await controller.ensureLoaded(), false);
	assert.equal(loads, 1);

	// User edits form, then parent passes a new initial snapshot
	controller.setMode('active');
	controller.hydrate(makeStatus({ more: false }));
	assert.equal(controller.state.current.more, false);
	assert.equal(controller.state.mode, 'active');
});

test('refresh updates pagination offset and pageNumber', async () => {
	const seenOffsets = [];
	const controller = mod.createProbeMonitorController({
		initial: makeStatus(),
		loadStatus: async (offset) => {
			seenOffsets.push(offset);
			return makeStatus({ more: false });
		}
	});

	assert.equal(await controller.refresh(50), true);
	assert.deepEqual(seenOffsets, [50]);
	assert.equal(controller.state.offset, 50);
	assert.equal(controller.state.pageNumber, 2);

	assert.equal(await controller.refresh(100), true);
	assert.deepEqual(seenOffsets, [50, 100]);
	assert.equal(controller.state.offset, 100);
	assert.equal(controller.state.pageNumber, 3);
});

test('client-side filtering, counts, blockedAddresses, and resetFilters', () => {
	const controller = mod.createProbeMonitorController({
		initial: makeStatus()
	});

	// Default hideDismissed = true hides f2
	assert.equal(controller.state.undismissedCount, 2);
	assert.equal(controller.state.visibleUndismissedCount, 2);
	assert.deepEqual(controller.state.visibleFindings.map((f) => f.id), ['f1', 'f3']);
	assert.equal(controller.state.blockedAddresses.has('203.0.113.10'), true);

	// Rule matching replaces hyphens with spaces
	controller.setQuery('wp login');
	assert.deepEqual(controller.state.visibleFindings.map((f) => f.id), ['f1']);

	// Show dismissed and clear query
	controller.setQuery('');
	controller.setHideDismissed(false);
	assert.deepEqual(controller.state.visibleFindings.map((f) => f.id), ['f1', 'f2', 'f3']);
	assert.equal(controller.state.visibleUndismissedCount, 2);

	// Exposure only
	controller.setExposureOnly(true);
	assert.deepEqual(controller.state.visibleFindings.map((f) => f.id), ['f1']);

	// Reset filters
	controller.resetFilters();
	assert.equal(controller.state.query, '');
	assert.equal(controller.state.hideDismissed, false);
	assert.equal(controller.state.exposureOnly, false);
	assert.equal(controller.state.visibleFindings.length, 3);
});

test('dismissVisible dispatches dismiss sequentially for visible undismissed findings and reloads current page', async () => {
	const events = [];
	let inFlight = 0;
	let maxInFlight = 0;
	const controller = mod.createProbeMonitorController({
		initial: makeStatus(),
		handleFinding: async (id, action) => {
			inFlight++;
			maxInFlight = Math.max(maxInFlight, inFlight);
			events.push(`${action}:${id}`);
			await Promise.resolve();
			inFlight--;
			return makeStatus();
		},
		loadStatus: async (offset) => {
			events.push(`load:${offset}`);
			const base = makeStatus();
			return {
				...base,
				findings: events.some((e) => e.startsWith('dismiss:'))
					? base.findings.map((f) => ({ ...f, dismissed: true }))
					: base.findings
			};
		}
	});

	await controller.refresh(50);
	events.length = 0;

	// Filter to only f1 so f3 is not dismissed
	controller.setQuery('alpha');
	const dismissed = await controller.dismissVisible();
	assert.equal(dismissed, 1);
	assert.equal(maxInFlight, 1);
	assert.deepEqual(events, ['dismiss:f1', 'load:50']);
	assert.equal(controller.state.busy, false);
	assert.equal(controller.state.dismissingAll, false);

	// No undismissed visible findings left -> returns 0 without calling API
	assert.equal(await controller.dismissVisible(), 0);
});

test('dismissVisible resets busy/dismissingAll and surfaces error on failure', async () => {
	const controller = mod.createProbeMonitorController({
		initial: makeStatus(),
		handleFinding: async () => {
			throw new ApiError(500, 'internal', 'dismiss failed');
		}
	});

	const count = await controller.dismissVisible();
	assert.equal(count, 0);
	assert.equal(controller.state.busy, false);
	assert.equal(controller.state.dismissingAll, false);
	assert.equal(controller.state.error, 'dismiss failed');
});

test('allowlist normalization, save, and single finding handle', async () => {
	const savedConfigs = [];
	const handled = [];
	const controller = mod.createProbeMonitorController({
		initial: makeStatus(),
		configure: async (cfg) => {
			savedConfigs.push(cfg);
			return makeStatus({ config: cfg });
		},
		handleFinding: async (id, action) => {
			handled.push({ id, action });
			return makeStatus();
		},
		loadStatus: async (offset) => makeStatus({ last_run: `page-${offset}` })
	});

	await controller.refresh(50);
	controller.setMode('active');
	controller.setReputation(false);
	controller.setAllow('  10.0.0.2   10.0.0.3\n\t192.168.0.0/16  \n');

	assert.equal(await controller.save(), true);
	assert.deepEqual(savedConfigs, [
		{
			mode: 'active',
			reputation: false,
			allow: ['10.0.0.2', '10.0.0.3', '192.168.0.0/16']
		}
	]);
	assert.equal(controller.state.offset, 0);
	assert.equal(controller.state.allow, '10.0.0.2\n10.0.0.3\n192.168.0.0/16');

	assert.equal(await controller.handle('f3', 'block'), true);
	assert.deepEqual(handled, [{ id: 'f3', action: 'block' }]);
	assert.equal(controller.state.current.last_run, 'page-0');
});

test('feed health summary handles null, undefined, 0001- timestamps, errors, and ok feeds', () => {
	const fmt = (s) => `at:${s}`;
	const awaitingNull = { name: 'a', updated: null };
	const awaitingUndef = { name: 'b', updated: undefined };
	const awaitingZero = { name: 'c', updated: '0001-01-01T00:00:00Z' };
	const okFeed = { name: 'd', updated: '2026-12-15T09:30:00Z' };
	const errFeed = { name: 'e', updated: null, error: 'fetch timeout' };

	assert.equal(mod.isFeedAwaitingUpdate(awaitingNull), true);
	assert.equal(mod.isFeedAwaitingUpdate(awaitingUndef), true);
	assert.equal(mod.isFeedAwaitingUpdate(awaitingZero), true);
	assert.equal(mod.isFeedAwaitingUpdate(okFeed), false);

	assert.equal(mod.feedStatusText(awaitingNull, fmt), 'Awaiting first update');
	assert.equal(mod.feedStatusText(awaitingUndef, fmt), 'Awaiting first update');
	assert.equal(mod.feedStatusText(awaitingZero, fmt), 'Awaiting first update');
	assert.equal(mod.feedStatusText(okFeed, fmt), 'at:2026-12-15T09:30:00Z');
	assert.equal(mod.feedStatusText(errFeed, fmt), 'fetch timeout');

	assert.equal(mod.feedDotClass(errFeed), 'bg-destructive');
	assert.equal(mod.feedDotClass(awaitingNull), 'bg-amber-500');
	assert.equal(mod.feedDotClass(okFeed), 'bg-ok');

	assert.equal(mod.feedSummaryDotClass([]), 'bg-muted-foreground/50');
	assert.equal(mod.feedSummaryDotClass([okFeed]), 'bg-ok');
	assert.equal(mod.feedSummaryDotClass([okFeed, awaitingNull]), 'bg-amber-500');
	assert.equal(mod.feedSummaryDotClass([okFeed, awaitingZero, errFeed]), 'bg-destructive');
	assert.equal(mod.countOkFeeds([okFeed, awaitingNull, awaitingZero, errFeed]), 1);
});
