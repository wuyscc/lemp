import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
});
after(async () => {
	await server?.close();
});

test('loads only the selected settings tab', async () => {
	const { load } = await server.ssrLoadModule('/src/routes/settings/+page.ts');
	const fixtures = {
		'/api/v1/system/timezone': { zone: 'UTC', zones: ['UTC'] },
		'/api/v1/system/acme-email': { email: '' },
		'/api/v1/nginx/files': [],
		'/api/v1/nginx/snippets': [],
		'/api/v1/sites?per_page=100&sort=domain': [],
		'/api/v1/db-server': { engine: 'mariadb' },
		'/api/v1/db-server/logging': { slow_enabled: true },
		'/api/v1/db-server/live': { users: [] },
		'/api/v1/security/ssh': {}
	};

	for (const [query, tab, expected] of [
		['', 'general', ['system/timezone', 'system/acme-email']],
		['?tab=nginx', 'nginx', ['nginx/files', 'nginx/snippets', 'sites?per_page=100&sort=domain']],
		['?tab=database', 'database', ['db-server', 'db-server/logging', 'db-server/live']],
		['?tab=ssh', 'ssh', ['security/ssh']]
	]) {
		const seen = [];
		const fetch = async (path) => {
			seen.push(path);
			assert.ok(Object.hasOwn(fixtures, path), path);
			return Response.json({ data: fixtures[path], meta: { total_pages: 1 } });
		};
		const result = await load({ url: new URL('http://localhost/settings' + query), fetch, parent: async () => ({ user: { role: 'admin' } }) }).request;
		assert.equal(result.value?.tab, tab);
		assert.deepEqual(seen.sort(), expected.map((path) => '/api/v1/' + path).sort());
	}
});

test('old Nginx page opens the Settings tab', async () => {
	const { load } = await server.ssrLoadModule('/src/routes/nginx/+page.ts');
	assert.throws(load, (redirect) => redirect.status === 308 && redirect.location === '/settings?tab=nginx');
});

test('old ClamAV settings URL opens the Security tab', async () => {
	const { load } = await server.ssrLoadModule('/src/routes/settings/+page.ts');
	assert.throws(() => load({ url: new URL('http://localhost/settings?tab=clamav') }),
		(redirect) => redirect.status === 308 && redirect.location === '/security?tab=clamav');
});

test('Security loads ClamAV and site options only for administrators', async () => {
	const { loadSecurityTab } = await server.ssrLoadModule('/src/routes/security/load-tab.ts');
	const seen = [];
	const fetch = async (path) => {
		seen.push(path);
		return Response.json({ data: path.endsWith('/clamav') ? { installed: true } : [], meta: { total_pages: 1 } });
	};
	const restricted = await loadSecurityTab('clamav', new URLSearchParams(), fetch);
	assert.equal(restricted.clamav, null);
	assert.deepEqual(seen, []);
	const admin = await loadSecurityTab('clamav', new URLSearchParams(), fetch, true);
	assert.deepEqual(admin.clamav, { installed: true });
	assert.deepEqual(seen.sort(), ['/api/v1/security/clamav', '/api/v1/sites?per_page=100&sort=domain']);
});

test('Security fail2ban tab loads only fail2ban status', async () => {
	const { loadSecurityTab } = await server.ssrLoadModule('/src/routes/security/load-tab.ts');
	const seen = [];
	const fetch = async (path) => {
		seen.push(path);
		return Response.json({ data: { installed: true, running: true, jails: [], truncated: false } });
	};
	const result = await loadSecurityTab('fail2ban', new URLSearchParams(), fetch, true);
	assert.equal(result.tab, 'fail2ban');
	assert.equal(result.probes, null);
	assert.equal(result.probeMonitor, null);
	assert.deepEqual(seen, ['/api/v1/security/fail2ban']);
});

test('Security probes tab loads probe policy and admin-only findings', async () => {
	const { loadSecurityTab } = await server.ssrLoadModule('/src/routes/security/load-tab.ts');
	const seenNonAdmin = [];
	const fetch = (seen) => async (path) => {
		seen.push(path);
		return Response.json({ data: path.endsWith('/probes') ? { mode: 'direct', trusted_proxies: [] } : { config: { mode: 'off', reputation: false, allow: [] }, proxy: false, findings: [], blocks: [], uncovered: [], feeds: [], last_run: null, error: '', more: false } });
	};
	const viewer = await loadSecurityTab('probes', new URLSearchParams(), fetch(seenNonAdmin), false);
	assert.equal(viewer.tab, 'probes');
	assert.deepEqual(viewer.probes, { mode: 'direct', trusted_proxies: [] });
	assert.equal(viewer.probeMonitor, null);
	assert.deepEqual(seenNonAdmin, ['/api/v1/security/probes']);

	const seenAdmin = [];
	const admin = await loadSecurityTab('probes', new URLSearchParams(), fetch(seenAdmin), true);
	assert.equal(admin.tab, 'probes');
	assert.ok(admin.probeMonitor);
	assert.deepEqual(seenAdmin.sort(), ['/api/v1/security/probes', '/api/v1/security/probes/findings?offset=0']);
});
