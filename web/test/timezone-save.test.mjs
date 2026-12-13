import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let m;
let ApiError;
let NETWORK_ERROR;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	m = await server.ssrLoadModule('/src/lib/timezone-save.ts');
	({ ApiError } = await server.ssrLoadModule('/src/lib/api/client.ts'));
	({ NETWORK_ERROR } = await server.ssrLoadModule('/src/lib/errors.ts'));
});
after(async () => {
	await server?.close();
});

const zone = 'Asia/Ho_Chi_Minh';
const noWait = async () => {};

test('the saved message mentions the nginx restart only when one is scheduled', () => {
	assert.equal(m.timezoneSavedMessage(zone, true), 'Timezone set to Asia/Ho_Chi_Minh. Nginx restarts in a few seconds, so the panel may reconnect.');
	assert.equal(m.timezoneSavedMessage(zone, false), 'Timezone set to Asia/Ho_Chi_Minh.');
});

test('a dropped save whose zone did change is reported as done', async () => {
	let waited = 0;
	let reads = 0;
	const out = await m.reconcileTimezoneSave(zone, new TypeError('Failed to fetch'), async () => (reads++, zone), async () => void waited++);
	assert.deepEqual(out, { ok: true, message: m.timezoneSavedMessage(zone, true) });
	assert.equal(waited, 1);
	assert.equal(reads, 1);
});

test('a dropped save whose zone did not change keeps the network error', async () => {
	const out = await m.reconcileTimezoneSave(zone, new TypeError('Failed to fetch'), async () => 'Etc/UTC', noWait);
	assert.deepEqual(out, { ok: false, error: NETWORK_ERROR });
});

test('a re-read that fails too keeps the network error', async () => {
	const out = await m.reconcileTimezoneSave(zone, new TypeError('Failed to fetch'), async () => { throw new TypeError('Failed to fetch'); }, noWait);
	assert.deepEqual(out, { ok: false, error: NETWORK_ERROR });
});

test('a proxy error page counts as a dropped connection', async () => {
	const out = await m.reconcileTimezoneSave(zone, new ApiError(502, 'http_error', 'Bad Gateway'), async () => zone, noWait);
	assert.equal(out.ok, true);
});

test('an API error is shown without re-reading', async () => {
	let reads = 0;
	const err = new ApiError(422, 'validation_failed', 'invalid input', [{ field: 'zone', message: 'is not a timezone this server knows' }]);
	const out = await m.reconcileTimezoneSave(zone, err, async () => (reads++, zone), noWait);
	assert.deepEqual(out, { ok: false, error: 'invalid input' });
	assert.equal(reads, 0);
	const busy = await m.reconcileTimezoneSave(zone, new ApiError(502, 'helper_unavailable', 'the privileged helper is unavailable'), async () => (reads++, zone), noWait);
	assert.equal(busy.ok, false);
	assert.equal(reads, 0);
});
