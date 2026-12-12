import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let m;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	m = await server.ssrLoadModule('/src/lib/php-ini.ts');
});
after(async () => {
	await server?.close();
});

test('units and ranges read as short suffixes', () => {
	assert.equal(m.iniUnit('memory_limit', { min: 1, max: 4096, unit: 'M' }), 'MB');
	assert.equal(m.iniUnit('max_execution_time', { min: 1, max: 3600 }), 's');
	assert.equal(m.iniUnit('max_input_vars', { min: 1, max: 100000 }), '');
	assert.equal(m.iniRange('max_execution_time', { min: 1, max: 3600 }), '1–3600 s');
	assert.equal(m.iniRange('max_input_vars', { min: 1, max: 100 }), '1–100');
});

test('placeholder shows the effective value without its unit', () => {
	assert.equal(m.iniPlaceholder('128M'), '128');
	assert.equal(m.iniPlaceholder('60'), '60');
	assert.equal(m.iniPlaceholder(undefined), 'default');
});

test('dirty detection treats blank and unset alike', () => {
	assert.equal(m.iniDirty({ a: 1, b: null }, { a: 1, b: null }), false);
	assert.equal(m.iniDirty({ a: 1, b: null }, { a: 1 }), false);
	assert.equal(m.iniDirty({ a: 2, b: null }, { a: 1, b: null }), true);
	assert.equal(m.iniDirty({ a: 1, b: 3 }, { a: 1, b: null }), true);
});

test('tab labels carry a count only when known', () => {
	assert.equal(m.countLabel('Installed', 4), 'Installed (4)');
	assert.equal(m.countLabel('Installed', undefined), 'Installed');
});
