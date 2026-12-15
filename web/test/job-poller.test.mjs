import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let createJobPoller;
let getToolJob;
let getClamAVJob;
let clamAVJobHref;
let loadConsole;
let describeConsoleJob;
let followsConsoleSite;
let jobConsoleReference;
let ApiError;

before(async () => {
	server = await createServer({
		server: { middlewareMode: true, ws: false },
		appType: 'custom'
	});
	({ createJobPoller } = await server.ssrLoadModule('/src/lib/jobs.svelte.ts'));
	({ ApiError } = await server.ssrLoadModule('/src/lib/api/client.ts'));
	({ getToolJob } = await server.ssrLoadModule('/src/lib/api/tools.ts'));
	({ getClamAVJob, clamAVJobHref } = await server.ssrLoadModule('/src/lib/api/host-security.ts'));
	({ load: loadConsole } = await server.ssrLoadModule('/src/routes/tools/jobs/[id]/+page.ts'));
	({ describeConsoleJob, followsConsoleSite, jobConsoleReference } = await server.ssrLoadModule('/src/lib/job-console.ts'));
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

test('the ClamAV console URL can be reopened and polls the ClamAV endpoint', async () => {
	const id = '0123456789abcdef';
	const url = new URL(clamAVJobHref(id), 'https://panel.example.org');
	const page = loadConsole({ params: { id }, url, fetch: () => assert.fail('ClamAV needs no tools catalog') });
	assert.equal(page.reference.adapter, 'clamav');
	assert.equal(page.reference.id, id);
	assert.deepEqual(await page.tools, []);
	const requested = [];
	const poller = createJobPoller((job, offset) => getClamAVJob(job, offset, async (path) => {
		requested.push(path);
		return Response.json({
			data: offset === 0
				? { state: 'running', output: 'start\n', next_offset: 6 }
				: { state: 'failed', output: '', next_offset: 6, error_code: 'interrupted',
				reports: [{ id: 'report-1', job: id, domain: 'example.org', status: 'clean', finding_count: 0 }] }
		});
	}));
	const result = await poller.start(id, { intervalMs: 0 });
	assert.equal(result.status.error_code, 'interrupted');
	assert.equal(result.status.reports[0].job, id);
	assert.equal(poller.output, 'start\n');
	assert.deepEqual(requested, [
		`/api/v1/security/clamav/jobs/${id}?offset=0`,
		`/api/v1/security/clamav/jobs/${id}?offset=6`
	]);
});

test('job type selects presentation and site lookup independently of the opening link', () => {
	const id = '0123456789abcdef';
	for (const [tool, origin, back, follows] of [
		['php.install', 'php', '/php', false],
		['packages.upgrade', 'updates', '/updates', false],
		['wp_install', 'sites', '/sites', true]
	]) {
		const fromStart = jobConsoleReference(id, origin);
		const fromHistory = jobConsoleReference(id, null);
		assert.deepEqual(describeConsoleJob(fromStart, { tool }, [], false), describeConsoleJob(fromHistory, { tool }, [], false));
		assert.equal(describeConsoleJob(fromHistory, { tool }, [], false).back.href, back);
		assert.equal(followsConsoleSite(fromStart, tool, false), follows);
		assert.equal(followsConsoleSite(fromHistory, tool, false), follows);
	}
});

test('an expired tools console still follows durable site state', () => {
	const reference = jobConsoleReference('0123456789abcdef', null);
	assert.equal(followsConsoleSite(reference, undefined, false), false);
	assert.equal(followsConsoleSite(reference, undefined, true), true);
	assert.equal(describeConsoleJob(reference, null, [], true).back.href, '/sites');
	assert.equal(followsConsoleSite(jobConsoleReference(reference.id, 'clamav'), undefined, true), false);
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
