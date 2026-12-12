import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let sites;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	sites = await server.ssrLoadModule('/src/lib/api/sites.ts');
});
after(async () => {
	await server?.close();
});

test('delete query carries only the flags that are on', () => {
	assert.equal(sites.deleteSiteQuery(), '');
	assert.equal(sites.deleteSiteQuery({ deleteFiles: false, deleteDatabase: false }), '');
	assert.equal(sites.deleteSiteQuery({ deleteFiles: true }), '?delete_files=true');
	assert.equal(sites.deleteSiteQuery({ deleteDatabase: true }), '?delete_database=true');
	assert.equal(sites.deleteSiteQuery({ deleteFiles: true, deleteDatabase: true }), '?delete_files=true&delete_database=true');
});

test('deleteSite sends the flags and returns the database warning', async () => {
	const calls = [];
	const f = async (url, init) => {
		calls.push([String(url), init.method]);
		return new Response(JSON.stringify({ data: { database_warning: 'drop failed' } }), { status: 200, headers: { 'content-type': 'application/json' } });
	};
	const result = await sites.deleteSite(7, { deleteFiles: true, deleteDatabase: true }, f);
	assert.match(calls[0][0], /sites\/7\?delete_files=true&delete_database=true$/);
	assert.equal(calls[0][1], 'DELETE');
	assert.equal(sites.databaseWarning(result), 'drop failed');
	assert.equal(sites.databaseWarning({}), '');
	assert.equal(sites.databaseWarning(null), '');
});
