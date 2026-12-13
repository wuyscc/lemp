import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let run;
let ApiError;
let NETWORK_ERROR;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	({ runActionCore: run } = await server.ssrLoadModule('/src/lib/action-runner.ts'));
	({ ApiError } = await server.ssrLoadModule('/src/lib/api/client.ts'));
	({ NETWORK_ERROR } = await server.ssrLoadModule('/src/lib/errors.ts'));
});
after(async () => {
	await server?.close();
});

function harness(extra = {}) {
	const log = [];
	return {
		log,
		opts: {
			busy: (b) => log.push(`busy:${b}`),
			onError: (m) => log.push(`error:${m}`),
			onSuccess: (v) => log.push(`success:${v}`),
			refresh: async () => void log.push('refresh'),
			...extra
		}
	};
}
const fail = async () => {
	throw new ApiError(409, 'conflict', 'already running');
};

test('success clears busy, then runs onSuccess, then refreshes', async () => {
	const h = harness();
	const r = await run(async () => 7, h.opts);
	assert.deepEqual(r, { ok: true, value: 7 });
	assert.deepEqual(h.log, ['busy:true', 'busy:false', 'success:7', 'refresh']);
});

test('failure reports the message, skips onSuccess and does not refresh by default', async () => {
	const h = harness();
	const r = await run(fail, h.opts);
	assert.deepEqual(r, { ok: false, error: 'already running' });
	assert.deepEqual(h.log, ['busy:true', 'busy:false', 'error:already running']);
});

test("'always' refreshes after a failure too", async () => {
	const h = harness({ invalidate: 'always' });
	await run(fail, h.opts);
	assert.deepEqual(h.log, ['busy:true', 'busy:false', 'error:already running', 'refresh']);
});

test("'never' does not refresh after success", async () => {
	const h = harness({ invalidate: 'never' });
	await run(async () => 1, h.opts);
	assert.deepEqual(h.log, ['busy:true', 'busy:false', 'success:1']);
});

test('a non-API failure gets the network message and the prefix', async () => {
	const h = harness({ errorPrefix: 'nginx: ' });
	const r = await run(async () => { throw new TypeError('Failed to fetch'); }, h.opts);
	assert.deepEqual(r, { ok: false, error: `nginx: ${NETWORK_ERROR}` });
	assert.equal(h.log[2], `error:nginx: ${NETWORK_ERROR}`);
});

test('every callback is optional', async () => {
	let refreshed = 0;
	const refresh = async () => void refreshed++;
	assert.equal((await run(async () => 1, { refresh })).ok, true);
	assert.equal((await run(fail, { refresh })).ok, false);
	assert.equal(refreshed, 1);
});
