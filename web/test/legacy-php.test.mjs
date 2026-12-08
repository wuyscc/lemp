import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let installPhpVersion;
let listLegacyPhpVersions;

before(async () => {
	server = await createServer({
		server: { middlewareMode: true, ws: false },
		appType: 'custom'
	});
	({ installPhpVersion, listLegacyPhpVersions } = await server.ssrLoadModule('/src/lib/api/php.ts'));
});

after(async () => {
	await server?.close();
});

test('the Advanced picker loads the separate legacy catalog', async () => {
	const versions = [{ version: '5.6', eol: '2018-12-31' }, { version: '7.3' }];
	assert.deepEqual(await listLegacyPhpVersions(async (path, request) => {
		assert.equal(path, '/api/v1/php/legacy');
		assert.equal(request.method, 'GET');
		return Response.json({ data: { versions } });
	}), versions);
});

test('only an acknowledged legacy request sends allow_eol', async () => {
	const requests = [];
	const fetch = async (path, request) => {
		assert.equal(path, '/api/v1/php/install');
		assert.equal(request.method, 'POST');
		requests.push(JSON.parse(request.body));
		return Response.json({ data: { job: 'install' } }, { status: 202 });
	};

	assert.deepEqual(await installPhpVersion('8.4', false, fetch), { job: 'install' });
	assert.deepEqual(await installPhpVersion('5.6', true, fetch), { job: 'install' });
	assert.deepEqual(requests, [{ version: '8.4' }, { version: '5.6', allow_eol: true }]);
});
