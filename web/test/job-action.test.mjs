import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let runJobActionCore;
let jobResultError;
let createJobAction;
let ApiError;
let NETWORK_ERROR;

before(async () => {
	server = await createServer({
		server: { middlewareMode: true, ws: false },
		appType: 'custom'
	});
	({ runJobActionCore, jobResultError } = await server.ssrLoadModule('/src/lib/job-action.ts'));
	({ createJobAction } = await server.ssrLoadModule('/src/lib/jobs.svelte.ts'));
	({ ApiError } = await server.ssrLoadModule('/src/lib/api/client.ts'));
	({ NETWORK_ERROR } = await server.ssrLoadModule('/src/lib/errors.ts'));
});

after(async () => {
	await server?.close();
});

const okStatus = {
	id: 'job-1',
	tool: 'php.install',
	state: 'ok',
	exit_code: 0,
	started_at: '2026-01-01T00:00:00Z',
	finished_at: '2026-01-01T00:00:01Z',
	output: 'done\n',
	offset: 0,
	next_offset: 5,
	truncated: false
};

const failedStatus = {
	...okStatus,
	state: 'failed',
	exit_code: 1,
	error_code: 'php_in_use'
};

test('jobResultError formats failed, timeout, gone, and error results', () => {
	assert.equal(jobResultError({ kind: 'failed', status: failedStatus }, 'Install PHP 8.3'), 'Install PHP 8.3 failed');
	assert.equal(jobResultError({ kind: 'timeout', status: { ...failedStatus, state: 'timeout' } }), 'Job timed out');
	assert.equal(jobResultError({ kind: 'gone' }, 'Install PHP 8.3'), 'Job no longer exists');
	assert.equal(jobResultError({ kind: 'error', message: 'Network lost' }), 'Network lost');
});

test('runJobActionCore runs start, onStarted, poll, refresh, onSuccess, and clears busy', async () => {
	const log = [];
	const outcome = await runJobActionCore({
		label: 'Install PHP 8.3',
		pollOptions: { intervalMs: 250 },
		busy: (b) => log.push(`busy:${b}`),
		start: async () => {
			log.push('start');
			return { job: 'job-1' };
		},
		onStarted: (res) => log.push(`started:${res.job}`),
		poller: {
			start: async (id, opts) => {
				log.push(`poll:${id}:${opts?.intervalMs}`);
				return { kind: 'ok', status: okStatus };
			}
		},
		refresh: async () => void log.push('refresh'),
		onSuccess: (res) => log.push(`success:${res.status.id}`),
		onError: (msg) => log.push(`error:${msg}`)
	});

	assert.equal(outcome.kind, 'ok');
	assert.deepEqual(log, [
		'busy:true',
		'start',
		'started:job-1',
		'poll:job-1:250',
		'refresh',
		'success:job-1',
		'busy:false'
	]);
});

test('runJobActionCore reports start failures without polling or refreshing', async () => {
	const log = [];
	const outcome = await runJobActionCore({
		busy: (b) => log.push(`busy:${b}`),
		start: async () => {
			throw new ApiError(409, 'conflict', 'already running');
		},
		onStarted: () => log.push('started'),
		poller: {
			start: async () => {
				log.push('poll');
				return { kind: 'ok', status: okStatus };
			}
		},
		refresh: async () => void log.push('refresh'),
		onSuccess: () => log.push('success'),
		onError: (msg, ctx) => log.push(`error:${ctx.phase}:${msg}`)
	});

	assert.deepEqual(outcome, { kind: 'start-error', error: 'already running' });
	assert.deepEqual(log, ['busy:true', 'error:start:already running', 'busy:false']);
});

test('runJobActionCore formats network start errors', async () => {
	let phase = '';
	let message = '';
	const outcome = await runJobActionCore({
		start: async () => {
			throw new TypeError('Failed to fetch');
		},
		poller: { start: async () => ({ kind: 'ok', status: okStatus }) },
		onError: (msg, ctx) => {
			phase = ctx.phase;
			message = msg;
		}
	});

	assert.equal(outcome.kind, 'start-error');
	assert.equal(phase, 'start');
	assert.equal(message, NETWORK_ERROR);
});

test('runJobActionCore respects invalidate policy on poll failure and refresh error on ok', async () => {
	const log = [];
	const failedOutcome = await runJobActionCore({
		label: 'Remove PHP 8.3',
		invalidate: 'always',
		start: async () => ({ job: 'job-2' }),
		poller: { start: async () => ({ kind: 'failed', status: failedStatus }) },
		refresh: async () => void log.push('refresh'),
		onError: (msg, ctx) => log.push(`error:${ctx.phase}:${msg}`)
	});
	assert.equal(failedOutcome.kind, 'failed');
	assert.equal(failedOutcome.error, 'Remove PHP 8.3 failed');
	assert.deepEqual(log, ['refresh', 'error:poll:Remove PHP 8.3 failed']);

	const refreshLog = [];
	const okWithRefreshErr = await runJobActionCore({
		start: async () => ({ job: 'job-3' }),
		poller: { start: async () => ({ kind: 'ok', status: okStatus }) },
		refresh: async () => {
			throw new ApiError(500, 'server_error', 'reload failed');
		},
		refreshErrorPrefix: 'Could not refresh PHP versions. ',
		onSuccess: () => refreshLog.push('success'),
		onError: (msg, ctx) => refreshLog.push(`error:${ctx.phase}:${msg}`)
	});
	assert.equal(okWithRefreshErr.kind, 'ok');
	assert.equal(okWithRefreshErr.refreshError, 'Could not refresh PHP versions. reload failed');
	assert.deepEqual(refreshLog, ['error:refresh:Could not refresh PHP versions. reload failed', 'success']);
});

test('runJobActionCore skips refresh, onSuccess, and onError when cancelled', async () => {
	const log = [];
	const outcome = await runJobActionCore({
		busy: (b) => log.push(`busy:${b}`),
		start: async () => ({ job: 'job-4' }),
		poller: { start: async () => ({ kind: 'cancelled' }) },
		refresh: async () => void log.push('refresh'),
		onSuccess: () => log.push('success'),
		onError: () => log.push('error')
	});

	assert.deepEqual(outcome, { kind: 'cancelled' });
	assert.deepEqual(log, ['busy:true', 'busy:false']);
});

test('createJobAction manages reactive busy, label, state, output, and error', async () => {
	const action = createJobAction(async () => ({
		...failedStatus,
		output: 'php in use\n'
	}));

	const outcome = await action.run({
		label: 'Remove PHP 8.3',
		pollOptions: { intervalMs: 0 },
		start: async () => ({ job: 'job-5' })
	});

	assert.equal(outcome.kind, 'failed');
	assert.equal(action.busy, false);
	assert.equal(action.label, 'Remove PHP 8.3');
	assert.equal(action.state, 'failed');
	assert.equal(action.output, 'php in use\n');
	assert.equal(action.error, 'Remove PHP 8.3 failed');

	action.clearError();
	assert.equal(action.error, '');
});
