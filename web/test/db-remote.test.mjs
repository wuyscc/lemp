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
	assert.ok(v.notes.some((n) => n.startsWith('No ufw or firewalld is active')));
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
