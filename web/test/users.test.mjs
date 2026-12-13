import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let users;
let nav;
let schemas;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	users = await server.ssrLoadModule('/src/lib/api/users.ts');
	nav = await server.ssrLoadModule('/src/lib/nav.ts');
	schemas = await server.ssrLoadModule('/src/lib/schemas/users.ts');
});
after(async () => {
	await server?.close();
});

const u = (id, role, disabled = false) => ({ id, username: `u${id}`, role, disabled, must_change: false, totp_enabled: false, created_at: '' });

test('the Users nav entry is shown to admins only', () => {
	const hrefs = (role) => nav.navFor(role).flatMap((g) => g.items.map((i) => i.href));
	assert.ok(hrefs('admin').includes('/users'));
	assert.ok(hrefs(undefined).includes('/users'), 'users from before roles are admins');
	assert.ok(!hrefs('operator').includes('/users'));
	assert.ok(!hrefs('viewer').includes('/users'));
	assert.ok(hrefs('viewer').includes('/security'));
});

test('isLastAdmin flags only the one enabled admin left', () => {
	const one = [u(1, 'admin'), u(2, 'admin', true), u(3, 'operator')];
	assert.equal(users.isLastAdmin(one[0], one), true);
	assert.equal(users.isLastAdmin(one[1], one), false, 'a disabled admin is not the last');
	assert.equal(users.isLastAdmin(one[2], one), false);
	const two = [u(1, 'admin'), u(2, 'admin')];
	assert.equal(users.isLastAdmin(two[0], two), false);
});

test('isAdmin treats a missing role as admin', () => {
	assert.equal(users.isAdmin({ role: 'admin' }), true);
	assert.equal(users.isAdmin({}), true);
	assert.equal(users.isAdmin({ role: 'viewer' }), false);
	assert.equal(users.isAdmin(null), true);
});

test('the create form needs a password only when not generating one', () => {
	const ok = (v) => schemas.createPanelUserSchema.safeParse(v).success;
	assert.equal(ok({ username: 'carol', role: 'viewer', generate: true, password: '' }), true);
	assert.equal(ok({ username: 'carol', role: 'viewer', generate: false, password: 'short' }), false);
	assert.equal(ok({ username: 'carol', role: 'viewer', generate: false, password: 'a-long-password' }), true);
	assert.equal(ok({ username: 'bad name', role: 'viewer', generate: true, password: '' }), false);
	assert.equal(ok({ username: 'carol', role: 'root', generate: true, password: '' }), false);
});
