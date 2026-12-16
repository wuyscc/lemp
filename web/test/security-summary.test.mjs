import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let m;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	m = await server.ssrLoadModule('/src/lib/security-summary.ts');
});
after(async () => {
	await server?.close();
});

const jail = (name, banned) => ({ name, currently_banned: banned, total_banned: 0, currently_failed: 0, total_failed: 0, banned_ips: [], ips_truncated: false });
const be = (name, installed, active) => ({ name, installed, active, ports: [], services: [], rules: 0, truncated: false });

test('isIPAddress accepts one address and rejects ranges and junk', () => {
	for (const ok of ['203.0.113.7', '::1', '2001:db8::1', ' 10.0.0.1 ']) assert.equal(m.isIPAddress(ok), true, ok);
	for (const bad of ['', '256.1.1.1', '1.2.3', '10.0.0.0/8', 'abc', 'fe80::1%eth0', '1.2.3.4.5']) assert.equal(m.isIPAddress(bad), false, bad);
});

test('banFormError names the missing or invalid field', () => {
	assert.deepEqual(m.banFormError('sshd', '1.2.3.4'), { jail: '', ip: '' });
	assert.equal(m.banFormError('', '1.2.3.4').jail, 'Choose a jail');
	assert.equal(m.banFormError('sshd', '').ip, 'Enter an IP address');
	assert.match(m.banFormError('sshd', 'nope').ip, /IPv4 or IPv6/);
});

test('fail2banSummary totals banned IPs and reports unavailable states', () => {
	assert.equal(m.fail2banSummary(null).value, 'Unavailable');
	assert.equal(m.fail2banSummary({ installed: false, running: false, jails: [], truncated: false }).value, 'Not installed');
	assert.equal(m.fail2banSummary({ installed: true, running: false, jails: [], truncated: false }).value, 'Not running');
	const s = m.fail2banSummary({ installed: true, running: true, jails: [jail('a', 2), jail('b', 3)], truncated: false });
	assert.deepEqual(s, { value: '5', detail: 'banned now across 2 jails' });
});

test('firewallSummary names active backends', () => {
	assert.equal(m.firewallSummary(null).value, 'Unavailable');
	assert.equal(m.firewallSummary({ backends: [be('nftables', true, false)] }).value, 'None active');
	assert.equal(m.firewallSummary({ backends: [be('nftables', true, true)] }).value, 'nftables');
});

test('sortBackends puts active first, then installed; sortJails puts banned first', () => {
	const sorted = m.sortBackends([be('nftables', false, false), be('nftables', true, false), be('nftables', true, true)]);
	assert.deepEqual(sorted.map((b) => [b.installed, b.active]), [[true, true], [true, false], [false, false]]);
	assert.deepEqual(m.sortJails([jail('b', 0), jail('a', 0), jail('z', 4)]).map((j) => j.name), ['z', 'a', 'b']);
});
