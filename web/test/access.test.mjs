import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let access;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	access = await server.ssrLoadModule('/src/lib/access.ts');
});
after(async () => {
	await server?.close();
});

test('can grants each role its capabilities', () => {
	const table = [
		['admin', 'admin', true],
		['admin', 'write', true],
		['operator', 'admin', false],
		['operator', 'write', true],
		['viewer', 'admin', false],
		['viewer', 'write', false]
	];
	for (const [role, capability, want] of table) {
		assert.equal(access.can({ role }, capability), want, `${role} ${capability}`);
	}
});

test('can treats a user without a role as an admin', () => {
	assert.equal(access.can({}, 'admin'), true);
	assert.equal(access.can({ role: undefined }, 'write'), true);
	assert.equal(access.can(null, 'admin'), true);
	assert.equal(access.can(undefined, 'admin'), true);
});

test('can grants an unknown role nothing', () => {
	assert.equal(access.can({ role: 'auditor' }, 'write'), false);
});
