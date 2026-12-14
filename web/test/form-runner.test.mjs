import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let runForm;
let ApiError;
let NETWORK_ERROR;

before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	({ runFormCore: runForm } = await server.ssrLoadModule('/src/lib/form-runner.ts'));
	({ ApiError } = await server.ssrLoadModule('/src/lib/api/client.ts'));
	({ NETWORK_ERROR } = await server.ssrLoadModule('/src/lib/errors.ts'));
});

after(async () => {
	await server?.close();
});

const makeForm = (data, valid = true) => ({ id: 'f', valid, posted: false, errors: {}, data });

function harness(extra = {}) {
	const log = [];
	let error = 'stale error';
	return {
		log,
		getError: () => error,
		opts: {
			setError: (m) => {
				error = m;
				log.push(`setError:${m}`);
			},
			submit: async (d) => d,
			onSuccess: (v) => log.push(`success:${JSON.stringify(v)}`),
			refresh: async () => void log.push('refresh'),
			notify: (m) => log.push(`toast:${m}`),
			...extra
		}
	};
}

test('success clears stale error, runs onSuccess, refreshes by default, then toasts', async () => {
	const h = harness({
		submit: async (d) => ({ saved: d.name }),
		toast: (v) => `Saved ${v.saved}`
	});
	const r = await runForm(makeForm({ name: 'alpha' }), h.opts);
	assert.deepEqual(r, { ok: true, value: { saved: 'alpha' } });
	assert.equal(h.getError(), '');
	assert.deepEqual(h.log, ['setError:', 'success:{"saved":"alpha"}', 'refresh', 'toast:Saved alpha']);
});

test("invalidate 'never' skips refresh after success but still runs onSuccess and toast", async () => {
	const h = harness({
		invalidate: 'never',
		toast: 'Done'
	});
	const r = await runForm(makeForm({ name: 'beta' }), h.opts);
	assert.equal(r.ok, true);
	assert.deepEqual(h.log, ['setError:', 'success:{"name":"beta"}', 'toast:Done']);
});

test('custom refresh callback is awaited on success', async () => {
	let refreshed = 0;
	const h = harness({
		refresh: async () => {
			refreshed += 1;
			h.log.push('custom-refresh');
		}
	});
	await runForm(makeForm({ name: 'gamma' }), h.opts);
	assert.equal(refreshed, 1);
	assert.deepEqual(h.log, ['setError:', 'success:{"name":"gamma"}', 'custom-refresh']);
});

test('invalid form clears stale error and skips submit and refresh', async () => {
	let submitted = false;
	const h = harness({
		submit: async () => {
			submitted = true;
		}
	});
	const r = await runForm(makeForm({ name: '' }, false), h.opts);
	assert.deepEqual(r, { ok: false, error: '' });
	assert.equal(submitted, false);
	assert.deepEqual(h.log, ['setError:']);
});

test('beforeSubmit returning false aborts without submitting or refreshing', async () => {
	let submitted = false;
	const h = harness({
		beforeSubmit: () => false,
		submit: async () => {
			submitted = true;
		}
	});
	const r = await runForm(makeForm({ name: 'x' }), h.opts);
	assert.deepEqual(r, { ok: false, error: '' });
	assert.equal(submitted, false);
	assert.deepEqual(h.log, ['setError:']);
});

test('ApiError maps field errors onto form using rename and leaves alert empty when all mapped', async () => {
	const form = makeForm({ host: '', password: '' });
	const h = harness({
		rename: (f) => f.replace(/^(config|secrets)\./, ''),
		submit: async () => {
			throw new ApiError(422, 'validation_failed', 'validation failed', [
				{ field: 'config.host', message: 'is required' },
				{ field: 'secrets.password', message: 'too short' }
			]);
		}
	});
	const r = await runForm(form, h.opts);
	assert.deepEqual(r, { ok: false, error: '' });
	assert.equal(h.getError(), '');
	assert.deepEqual(form.errors.host, ['is required']);
	assert.deepEqual(form.errors.password, ['too short']);
	assert.deepEqual(h.log, ['setError:', 'setError:']);
});

test('unmapped server field errors are surfaced in formError instead of being dropped', async () => {
	const form = makeForm({ name: 'a' });
	const h = harness({
		submit: async () => {
			throw new ApiError(422, 'validation_failed', 'validation failed', [
				{ field: 'hidden_field', message: 'is invalid' }
			]);
		}
	});
	const r = await runForm(form, h.opts);
	assert.equal(r.ok, false);
	assert.equal(r.error, 'validation failed: hidden_field is invalid');
	assert.equal(h.getError(), 'validation failed: hidden_field is invalid');
	assert.deepEqual(form.errors, {});
});

test('non-ApiError / network failures map to NETWORK_ERROR and never reject', async () => {
	const form = makeForm({ name: 'a' });
	let seenError;
	const h = harness({
		onError: (e, msg) => {
			seenError = { e, msg };
		},
		submit: async () => {
			throw new TypeError('Failed to fetch');
		}
	});
	const r = await runForm(form, h.opts);
	assert.deepEqual(r, { ok: false, error: NETWORK_ERROR });
	assert.equal(h.getError(), NETWORK_ERROR);
	assert.equal(seenError.msg, NETWORK_ERROR);
	assert.ok(seenError.e instanceof TypeError);
});
