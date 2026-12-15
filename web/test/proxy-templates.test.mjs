import assert from 'node:assert/strict';
import net from 'node:net';
import test from 'node:test';
import {
	MAX_TRUSTED_PROXIES,
	PROXY_TEMPLATES,
	mergeTrustedProxies,
	parseTrustedProxies
} from '../src/lib/proxy-templates.ts';

function isValidCIDR(entry) {
	const slash = entry.indexOf('/');
	if (slash === -1) return net.isIP(entry) !== 0;
	const ip = entry.slice(0, slash);
	const prefix = Number(entry.slice(slash + 1));
	if (!Number.isInteger(prefix) || prefix <= 0) return false;
	const version = net.isIP(ip);
	if (version === 4) return prefix <= 32;
	if (version === 6) return prefix <= 128;
	return false;
}

test('PROXY_TEMPLATES contains valid unique CIDRs within the backend limit', () => {
	assert.ok(PROXY_TEMPLATES.length >= 4);
	for (const tpl of PROXY_TEMPLATES) {
		assert.ok(tpl.entries.length > 0, `${tpl.id} has entries`);
		assert.ok(tpl.entries.length <= MAX_TRUSTED_PROXIES, `${tpl.id} fits within limit`);
		assert.equal(new Set(tpl.entries).size, tpl.entries.length, `${tpl.id} has no duplicates`);
		for (const entry of tpl.entries) {
			assert.ok(isValidCIDR(entry), `${tpl.id} invalid CIDR: ${entry}`);
		}
	}
	const combined = PROXY_TEMPLATES.flatMap((tpl) => tpl.entries);
	assert.ok(new Set(combined).size <= MAX_TRUSTED_PROXIES);
});

test('parseTrustedProxies handles commas, spaces, and newlines', () => {
	assert.deepEqual(parseTrustedProxies('  10.0.0.0/8, 127.0.0.1/32\n::1/128  '), [
		'10.0.0.0/8',
		'127.0.0.1/32',
		'::1/128'
	]);
	assert.deepEqual(parseTrustedProxies('   \n  '), []);
});

test('mergeTrustedProxies preserves existing entries and avoids duplicates', () => {
	const initial = '192.0.2.10\n127.0.0.1/32';
	const merged = mergeTrustedProxies(initial, ['127.0.0.1/32', '::1/128']);
	assert.equal(merged, '192.0.2.10\n127.0.0.1/32\n::1/128');
	assert.equal(mergeTrustedProxies(merged, ['127.0.0.1/32', '::1/128']), merged);
});
