import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { setImmediate } from 'node:timers/promises';
import { test } from 'node:test';
import { compileModule } from 'svelte/compiler';
import ts from 'typescript';

const source = await readFile(new URL('../src/lib/request-state.svelte.ts', import.meta.url), 'utf8');
const { outputText } = ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.ESNext } });
const localSource = outputText
	.replace(/import\s*\{[^}]*\}\s*from\s*['"]\$app\/navigation['"];?\n?/, 'const invalidate = async () => {};\n')
	.replace(/import\s*\{[^}]*\}\s*from\s*['"]#lib\/errors\.js['"];?\n?/, 'const requestError = (e) => (e instanceof Error ? e.message : String(e));\n');
const { js } = compileModule(`
${localSource}
export function track(initial) {
	let selection = $state.raw(initial);
	let state;
	const stop = $effect.root(() => { state = requestState(() => selection); });
	return { state, select: (source) => { selection = source; }, stop };
}
`, { generate: 'client', filename: 'request-state.svelte.js' });
const fixture = js.code.replace(/(from |import )(['"])(svelte\/[^'"]+)\2/g,
	(_match, prefix, quote, specifier) => `${prefix}${quote}${import.meta.resolve(specifier)}${quote}`);
const { track } = await import(`data:text/javascript;base64,${Buffer.from(fixture).toString('base64')}`);

function pending(identity) {
	const { promise, resolve } = Promise.withResolvers();
	return { source: { request: promise, identity }, resolve };
}

const success = (id) => ({ ok: true, value: { id }, error: null });

test('request state preserves same-tab rows, rejects late replies and exposes the latest retry result', async (t) => {
	const first = pending('databases');
	const { state, select, stop } = track(first.source);
	t.after(stop);
	assert.equal(state.result, undefined);
	first.resolve(success('existing'));
	await setImmediate();
	assert.deepEqual(state.value, { id: 'existing' });

	const refresh = pending('databases');
	select(refresh.source);
	assert.equal(state.result, undefined);
	assert.deepEqual(state.value, { id: 'existing' });
	await setImmediate();

	const switchTab = pending('users');
	select(switchTab.source);
	assert.equal(state.value, undefined);
	switchTab.resolve(success('new'));
	await setImmediate();
	refresh.resolve(success('stale'));
	await setImmediate();
	assert.deepEqual(state.value, { id: 'new' });
	assert.deepEqual(state.result, success('new'));

	const failure = pending('users');
	select(failure.source);
	failure.resolve({ ok: false, value: null, error: 'Unavailable' });
	await setImmediate();
	assert.equal(state.result.error, 'Unavailable');
	assert.deepEqual(state.value, { id: 'new' });

	const retry = pending('users');
	select(retry.source);
	assert.equal(state.result, undefined);
	retry.resolve(success('retried'));
	await setImmediate();
	assert.deepEqual(state.result, success('retried'));
});
