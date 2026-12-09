import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let load;

before(async () => {
	server = await createServer({
		server: { middlewareMode: true, ws: false },
		appType: 'custom'
	});
	({ load } = await server.ssrLoadModule('/src/routes/databases/+page.ts'));
});

after(async () => {
	await server?.close();
});

for (const tab of ['databases', 'users']) {
	test(`the ${tab} tab uses the sync inventory before reading the registry`, async () => {
		let synced = false;
		const inventory = { databases: [], users: [], grants: [] };
		const fetch = async (path, request) => {
			if (path === '/api/v1/db-server') return Response.json({ data: { engine: 'mariadb' } });
			if (path === '/api/v1/db-server/sync') {
				assert.equal(synced, false);
				assert.equal(request.method, 'POST');
				await new Promise((resolve) => setImmediate(resolve));
				synced = true;
				return Response.json({ data: inventory });
			}
			assert.notEqual(path, '/api/v1/db-server/live');
			assert.equal(synced, true, path);
			return Response.json({ data: [{ id: 2 }], meta: { total: 1 } });
		};
		const page = await load({ fetch, url: new URL(`http://localhost/databases?tab=${tab}`) });
		assert.equal(synced, true);
		assert.deepEqual(page[tab], [{ id: 2 }]);
		assert.deepEqual(page.live, inventory);
		assert.equal(page.syncError, null);
	});
}

test('a helper failure leaves the registry visible and exposes the sync error', async () => {
	const message = 'the privileged helper is unavailable';
	const fetch = async (path) => {
		if (path === '/api/v1/db-server') return Response.json({ data: { engine: 'mariadb' } });
		assert.notEqual(path, '/api/v1/db-server/live');
		if (path === '/api/v1/db-server/sync') {
			return Response.json({ error: { code: 'helper_unavailable', message } }, { status: 502 });
		}
		return Response.json({ data: [{ id: 1, name: 'existing' }], meta: { total: 1 } });
	};
	const page = await load({ fetch, url: new URL('http://localhost/databases') });
	assert.deepEqual(page.databases, [{ id: 1, name: 'existing' }]);
	assert.equal(page.live, null);
	assert.equal(page.syncError, message);
});

test('a registry write error still allows read-only discovery', async () => {
	const inventory = { databases: [{ name: 'unmanaged', adoptable: true }], users: [], grants: [] };
	const fetch = async (path) => {
		if (path === '/api/v1/db-server') return Response.json({ data: { engine: 'mariadb' } });
		if (path === '/api/v1/db-server/sync') {
			return Response.json({ error: { code: 'internal', message: 'internal error' } }, { status: 500 });
		}
		if (path === '/api/v1/db-server/live') return Response.json({ data: inventory });
		return Response.json({ data: [{ id: 1 }], meta: { total: 1 } });
	};
	const page = await load({ fetch, url: new URL('http://localhost/databases') });
	assert.deepEqual(page.databases, [{ id: 1 }]);
	assert.deepEqual(page.live, inventory);
	assert.equal(page.syncError, 'internal error');
});
