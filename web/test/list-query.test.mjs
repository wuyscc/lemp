import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let m;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	m = await server.ssrLoadModule('/src/lib/list-query.svelte.ts');
});
after(async () => {
	await server?.close();
});

const base = 'http://x/sites?q=a&page=3&sort=domain';

test('changes reset page', () => {
	assert.equal(m.listHref(base, { status: 'active' }).search, '?q=a&sort=domain&status=active');
});
test('setting page keeps it', () => {
	assert.equal(m.listHref(base, { page: '2' }).search, '?q=a&page=2&sort=domain');
});
test('null deletes a param and page=null clears page', () => {
	assert.equal(m.listHref(base, { q: null }).search, '?sort=domain');
	assert.equal(m.listHref(base, { page: null }).search, '?q=a&sort=domain');
});
test('empty string deletes', () => {
	assert.equal(m.listHref(base, { q: '' }).searchParams.has('q'), false);
});
test('nextSort', () => {
	assert.equal(m.nextSort('domain', 'domain', 'domain'), '-domain');
	assert.equal(m.nextSort('-domain', 'domain', 'domain'), null);
	assert.equal(m.nextSort('domain', 'status', 'domain'), 'status');
	assert.equal(m.nextSort('-status', 'status', 'domain'), 'status');
	assert.equal(m.nextSort('status', 'status', 'domain'), '-status');
});
