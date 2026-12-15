import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let createLogStreamController;
let logRequestKey;
let ApiError;
let MAX_BUFFER;

before(async () => {
	server = await createServer({
		server: { middlewareMode: true, ws: false },
		appType: 'custom'
	});
	({ createLogStreamController, logRequestKey } = await server.ssrLoadModule('/src/lib/log-viewer.ts'));
	({ ApiError } = await server.ssrLoadModule('/src/lib/api/client.ts'));
	({ MAX_BUFFER } = await server.ssrLoadModule('/src/lib/format.ts'));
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

function createFakeEventSource(url) {
	const listeners = new Map();
	return {
		url,
		readyState: 0,
		closed: false,
		onerror: null,
		addEventListener(type, fn) {
			if (!listeners.has(type)) listeners.set(type, []);
			listeners.get(type).push(fn);
		},
		emit(type, data) {
			const ev = data === undefined ? {} : { data: JSON.stringify(data) };
			for (const fn of listeners.get(type) ?? []) fn(ev);
		},
		triggerError(readyState) {
			this.readyState = readyState;
			this.onerror?.({});
		},
		close() {
			this.readyState = 2;
			this.closed = true;
		}
	};
}

test('drops stale tailLog response on rapid file switch', async () => {
	const first = deferred();
	const second = deferred();
	const reasons = [];

	const controller = createLogStreamController({
		tailLog: async (file) => (file === 'nginx-access' ? first.promise : second.promise),
		onChange: (_state, reason) => {
			if (reason) reasons.push(reason);
		}
	});

	const p1 = controller.start({ file: 'nginx-access', query: '', lines: 200, follow: false });
	const p2 = controller.start({ file: 'php-fpm', query: '', lines: 200, follow: false });

	second.resolve({ lines: ['php-line-1', 'php-line-2'] });
	await p2;

	first.resolve({ lines: ['stale-nginx-line'] });
	await p1;

	assert.equal(controller.state.key, logRequestKey({ file: 'php-fpm', query: '', lines: 200 }));
	assert.deepEqual(controller.state.rows, ['php-line-1', 'php-line-2']);
	assert.equal(controller.state.loading, false);
	assert.deepEqual(reasons, ['tail']);
});

test('truncates appended SSE lines to MAX_BUFFER', async () => {
	const sources = [];
	const initial = Array.from({ length: MAX_BUFFER - 2 }, (_, i) => `line-${i}`);

	const controller = createLogStreamController({
		tailLog: async () => ({ lines: initial }),
		createEventSource: (url) => {
			const es = createFakeEventSource(url);
			sources.push(es);
			return es;
		}
	});

	await controller.start({ file: 'app-log', query: 'err', lines: 200, follow: true });
	assert.equal(sources.length, 1);
	assert.equal(sources[0].url, '/api/v1/logs/app-log/stream?q=err');

	sources[0].emit('lines', ['new-1', 'new-2', 'new-3', 'new-4', 'new-5']);

	assert.equal(controller.state.rows.length, MAX_BUFFER);
	assert.equal(controller.state.rows[0], 'line-3');
	assert.equal(controller.state.rows.at(-1), 'new-5');
});

test('maps 404 not_found to missing state and clears result', async () => {
	const controller = createLogStreamController({
		tailLog: async () => {
			throw new ApiError(404, 'not_found', 'Log file not found');
		}
	});

	await controller.start({ file: 'missing-log', query: '', lines: 100, follow: false });

	assert.equal(controller.state.missing, true);
	assert.equal(controller.state.error, '');
	assert.equal(controller.state.result, undefined);
	assert.deepEqual(controller.state.rows, []);
	assert.equal(controller.state.loading, false);
});

test('handles SSE ready, lines, and fail events', async () => {
	const sources = [];
	const events = [];

	const controller = createLogStreamController({
		tailLog: async () => ({ lines: ['initial'] }),
		createEventSource: (url) => {
			const es = createFakeEventSource(url);
			sources.push(es);
			return es;
		},
		onChange: (state, reason) => {
			events.push({ live: state.live, error: state.error, rows: state.rows, reason });
		}
	});

	await controller.start({ file: 'nginx-error', query: '', lines: 200, follow: true });
	const es = sources[0];

	es.emit('ready');
	assert.equal(controller.state.live, true);

	es.emit('lines', ['next-1', 'next-2']);
	assert.deepEqual(controller.state.rows, ['initial', 'next-1', 'next-2']);
	assert.equal(events.at(-1)?.reason, 'lines');

	es.emit('fail');
	assert.equal(controller.state.live, false);
	assert.equal(controller.state.error, 'The log can no longer be followed.');
	assert.equal(es.closed, true);
});

test('distinguishes transient SSE onerror from EventSource.CLOSED', async () => {
	const sources = [];

	const controller = createLogStreamController({
		tailLog: async () => ({ lines: ['initial'] }),
		createEventSource: (url) => {
			const es = createFakeEventSource(url);
			sources.push(es);
			return es;
		}
	});

	await controller.start({ file: 'nginx-error', query: '', lines: 200, follow: true });
	const es = sources[0];

	es.emit('ready');
	assert.equal(controller.state.live, true);

	// Transient error (CONNECTING = 0): browser will reconnect, no error message yet.
	es.triggerError(0);
	assert.equal(controller.state.live, false);
	assert.equal(controller.state.error, '');

	// Reconnected.
	es.emit('ready');
	assert.equal(controller.state.live, true);

	// Permanent close (CLOSED = 2): surface connection-lost error.
	es.triggerError(2);
	assert.equal(controller.state.live, false);
	assert.equal(controller.state.error, 'Lost the connection to the log stream.');
});
