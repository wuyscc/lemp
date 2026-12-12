import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let mod;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	mod = await server.ssrLoadModule('/src/lib/sites-empty.ts');
});
after(async () => {
	await server?.close();
});

test('rows present means no empty state', () => {
	assert.equal(mod.sitesEmpty(3, 3, null, null).kind, 'none');
});
test('no sites and no filters', () => {
	assert.equal(mod.sitesEmpty(0, 0, null, null).kind, 'empty');
	assert.equal(mod.sitesEmpty(0, 0, '  ', '').kind, 'empty');
});
test('filters name the search and status', () => {
	const r = mod.sitesEmpty(0, 0, 'foo', 'active');
	assert.equal(r.kind, 'filtered');
	assert.match(r.description, /“foo”/);
	assert.match(r.description, /status active/);
	assert.match(mod.sitesEmpty(0, 0, null, 'disabled').description, /status disabled/);
});
test('page past the end when total is positive', () => {
	assert.equal(mod.sitesEmpty(0, 5, 'x', null).kind, 'page');
});
