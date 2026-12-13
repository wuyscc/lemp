import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let m;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	m = await server.ssrLoadModule('/src/lib/db-remote.ts');
});
after(async () => {
	await server?.close();
});

const base = {
	enabled: false, bind_address: '127.0.0.1', port: 3306, listening_public: false, setting: 'local',
	server_reachable: true, x_plugin: false, file: '/etc/mysql/mysql.conf.d/zz-lemp-network.cnf',
	firewall: { active: false, port_rule: false }
};

test('local only is calm and offers no restrict action', () => {
	const v = m.remoteAccessView(base);
	assert.equal(v.tone, 'ok');
	assert.equal(v.restrict, false);
	assert.match(v.status, /^Local only/);
});

test('an existing host exposed by the engine defaults warns and offers to restrict', () => {
	const v = m.remoteAccessView({ ...base, setting: 'unset', bind_address: '*', listening_public: true, x_plugin: true, x_port: 33060 });
	assert.equal(v.tone, 'warn');
	assert.equal(v.restrict, true);
	assert.match(v.status, /never turned Remote access on/);
	assert.match(v.status, /every interface, port 3306/);
	assert.ok(v.notes.some((n) => n.includes('X Protocol') && n.includes('33060')));
	assert.ok(v.notes.some((n) => n.startsWith('No active ufw or firewalld was found') && n.includes('cloud provider')));
});

test('remote access on warns, names the firewall state and offers to restrict', () => {
	const on = { ...base, enabled: true, setting: 'remote', bind_address: '0.0.0.0', listening_public: true };
	let v = m.remoteAccessView({ ...on, firewall: { active: true, backend: 'ufw', port_rule: false } });
	assert.equal(v.tone, 'warn');
	assert.equal(v.restrict, true);
	assert.match(v.status, /^Remote access is on/);
	assert.ok(v.notes.includes('ufw is active and shows no rule for port 3306, so other hosts are probably blocked until you allow them.'));
	v = m.remoteAccessView({ ...on, firewall: { active: true, backend: 'firewalld', port_rule: true } });
	assert.ok(v.notes.some((n) => n.startsWith('firewalld has a rule for port 3306')));
});

test('a hand-edited file is reported and never offered for restricting', () => {
	const v = m.remoteAccessView({ ...base, setting: 'custom', bind_address: '10.0.0.5', listening_public: true });
	assert.equal(v.tone, 'warn');
	assert.equal(v.restrict, false);
	assert.ok(v.notes[0].includes('edited by hand'));
});

test('a server that cannot be asked is unknown, restrict only when the panel turned it on', () => {
	assert.equal(m.remoteAccessView({ ...base, server_reachable: false }).tone, 'unknown');
	assert.equal(m.remoteAccessView({ ...base, server_reachable: false }).restrict, false);
	assert.equal(m.remoteAccessView({ ...base, server_reachable: false, enabled: true, setting: 'remote' }).restrict, true);
});

test('the firewall note says when the firewall could not be checked', () => {
	assert.match(m.firewallNote({ ...base, firewall: null }), /^Could not check the firewall/);
});

test('the description is true for the server state', () => {
	assert.match(m.remoteAccessIntro(base), /^Off: the database server listens on 127\.0\.0\.1 only/);
	const exposed = m.remoteAccessIntro({ ...base, setting: 'unset', bind_address: '*', listening_public: true });
	assert.match(exposed, /off in the panel, but the database server's own settings make it listen beyond this server/);
	assert.doesNotMatch(exposed, /listens on 127\.0\.0\.1 only/);
	assert.match(m.remoteAccessIntro({ ...base, enabled: true, setting: 'remote', bind_address: '0.0.0.0', listening_public: true }), /^Apps on other servers may connect/);
	for (const t of [base, { ...base, enabled: true }]) assert.match(m.remoteAccessIntro(t), /restarts the database server/);
});

test('remote accounts are those whose host is not local', () => {
	const users = [
		{ user: 'app', host: 'localhost' }, { user: 'app', host: '127.0.0.1' }, { user: 'v6', host: '::1' },
		{ user: 'report', host: '203.0.113.5' }, { user: 'any', host: '%' }, { user: 'ci', host: 'ci.example.com' }
	];
	assert.deepEqual(m.remoteAccounts(users), ['report@203.0.113.5', 'any@%', 'ci@ci.example.com']);
	assert.deepEqual(m.remoteAccounts([]), []);
});

test('the restrict warning names the restart, X Protocol clients and the affected accounts', () => {
	const exposed = { ...base, setting: 'unset', bind_address: '*', listening_public: true, x_plugin: true, x_port: 33060 };
	let lines = m.restrictWarning(exposed, ['report@203.0.113.5', 'ci@ci.example.com']);
	assert.match(lines[0], /restarts now/);
	assert.ok(lines.some((l) => l.includes('MySQL Shell and MySQL Router')));
	assert.ok(lines.some((l) => l.includes('X Protocol on port 33060 is turned off')));
	assert.equal(lines.at(-1), '2 database accounts can only log in from another host and will stop working:');
	lines = m.restrictWarning(base, ['a@b']);
	assert.equal(lines.at(-1), '1 database account can only log in from another host and will stop working:');
	assert.ok(!lines.some((l) => l.includes('X Protocol on port')));
	assert.match(m.restrictWarning(base, []).at(-1), /No database account has a host other than localhost/);
	assert.match(m.restrictWarning(base, null).at(-1), /could not list the database accounts/);
});
