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
