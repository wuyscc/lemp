import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let createJobPoller;
let getToolJob;
let ApiError;

before(async () => {
	server = await createServer({
		server: { middlewareMode: true, ws: false },
		appType: 'custom'
	});
	({ createJobPoller } = await server.ssrLoadModule('/src/lib/jobs.svelte.ts'));
	({ ApiError } = await server.ssrLoadModule('/src/lib/api/client.ts'));
	({ getToolJob } = await server.ssrLoadModule('/src/lib/api/tools.ts'));
});

after(async () => {
	await server?.close();
});

test('polls incremental output and returns completion without replaying one-shot secrets', async () => {
	const offsets = [];
	const secrets = [{ label: 'Login password', value: 'test password' }];
	const poller = createJobPoller(async (_id, offset) => {
		offsets.push(offset);
		if (offset === 0) return { state: 'running', output: 'first\n', next_offset: 6 };
		return { state: 'ok', output: 'done\n', next_offset: 11, secrets };
	});

	const result = await poller.start('job', { intervalMs: 0 });
	assert.equal(result.kind, 'ok');
	assert.equal(poller.running, false);
	assert.deepEqual(offsets, [0, 6]);
	assert.equal(poller.output, 'first\ndone\n');
	assert.equal('secrets' in result.status, false);
	assert.equal('secrets' in poller.job, false);
	assert.deepEqual(poller.secrets, secrets);
});

test('a replaced poll cannot publish its pending response', async () => {
	let resolvePending;
	const pending = new Promise((resolve) => {
		resolvePending = resolve;
	});
	const poller = createJobPoller(async (id) => {
		if (id === 'old') return pending;
		return { state: 'failed', output: 'in use\n', next_offset: 7, error_code: 'php_in_use' };
	});

	const old = poller.start('old');
	const current = await poller.start('new');
	resolvePending({ state: 'ok', output: 'old\n', next_offset: 4 });
	assert.deepEqual(await old, { kind: 'cancelled' });
	assert.equal(current.kind, 'failed');
	assert.equal(current.status.error_code, 'php_in_use');
	assert.equal(poller.output, 'in use\n');
});

test('a missing job ends immediately while a transport error can be retried', async () => {
	let attempts = 0;
	const poller = createJobPoller(async () => {
		attempts++;
		if (attempts === 1) throw new Error('connection reset');
		throw new ApiError(404, 'not_found', 'no such job');
	});

	assert.deepEqual(await poller.start('job', { intervalMs: 0 }), { kind: 'gone' });
	assert.equal(attempts, 2);
	assert.equal(poller.running, false);
});

test('missing status data exhausts the retry budget and stops polling', async () => {
	let attempts = 0;
	const poller = createJobPoller((id, offset) =>
		getToolJob(id, offset, async () => {
			attempts++;
			return new Response('<html>Proxy response</html>', { status: 200 });
		})
	);

	const result = await poller.start('job', { intervalMs: 0 });
	assert.equal(result.kind, 'error');
	assert.equal(attempts, 4);
	assert.equal(poller.running, false);
});
