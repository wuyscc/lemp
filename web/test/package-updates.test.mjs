import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let m;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	m = await server.ssrLoadModule('/src/lib/package-updates.ts');
});
after(async () => {
	await server?.close();
});

const row = (name) => ({ name, installed: '1.0-1', candidate: '1.1-1' });
const status = (n, extra = {}) => ({ checked_at: '2026-12-12T10:00:00Z', updates: Array.from({ length: n }, (_, i) => row(`pkg${i}`)), stale: false, ...extra });

test('plural picks the singular only for one', () => {
	assert.equal(m.plural(1, 'package'), '1 package');
	assert.equal(m.plural(0, 'package'), '0 packages');
	assert.equal(m.plural(13, 'LEMP package'), '13 LEMP packages');
	assert.equal(m.plural(2, 'entry', 'entries'), '2 entries');
});

test('relativeTime rounds to the largest unit and never goes negative', () => {
	const now = Date.parse('2026-12-12T12:00:00Z');
	assert.equal(m.relativeTime('2026-12-12T11:59:30Z', now), 'just now');
	assert.equal(m.relativeTime('2026-12-12T12:05:00Z', now), 'just now');
	assert.equal(m.relativeTime('2026-12-12T11:59:00Z', now), '1 minute ago');
	assert.equal(m.relativeTime('2026-12-12T11:15:00Z', now), '45 minutes ago');
	assert.equal(m.relativeTime('2026-12-12T09:00:00Z', now), '3 hours ago');
	assert.equal(m.relativeTime('2026-12-10T12:00:00Z', now), '2 days ago');
	assert.equal(m.relativeTime('nonsense', now), 'at an unknown time');
});

test('updatesSummary states the situation in one sentence per scope', () => {
	assert.equal(m.updatesSummary('lemp', status(13)), '13 LEMP packages can be upgraded');
	assert.equal(m.updatesSummary('lemp', status(1)), '1 LEMP package can be upgraded');
	assert.equal(m.updatesSummary('system', status(40)), '40 system packages can be upgraded');
	assert.equal(m.updatesSummary('lemp', status(0)), 'LEMP packages are up to date');
	assert.equal(m.updatesSummary('system', status(0)), 'Every system package is up to date');
	assert.equal(m.updatesSummary('lemp', { updates: [], stale: true }), 'No package check has run yet');
	assert.equal(m.updatesSummary('lemp', { updates: [], stale: true, error: 'apt failed' }), 'The package check failed');
});

test('upgrade command, label and confirm text name exactly what runs', () => {
	assert.equal(m.upgradeCommand('lemp'), 'sudo meow packages upgrade');
	assert.equal(m.upgradeCommand('system'), 'sudo meow packages upgrade --system');
	assert.equal(m.upgradeLabel(1), 'Upgrade 1 package');
	assert.equal(m.upgradeLabel(13), 'Upgrade 13 packages');

	const lemp = m.upgradeConfirm('lemp', 3);
	assert.equal(lemp.title, 'Upgrade LEMP packages');
	assert.equal(lemp.command, 'meow packages upgrade --yes');
	assert.match(lemp.lines[0], /3 LEMP packages listed here/);
	assert.ok(lemp.lines.some((l) => /nginx and PHP-FPM reload and the database may restart/.test(l)));
	assert.ok(lemp.lines.some((l) => /No packages are removed/.test(l)));

	const system = m.upgradeConfirm('system', 1);
	assert.equal(system.command, 'meow packages upgrade --yes --system');
	assert.ok(system.lines.some((l) => /other services .*may restart.*kernel update needs a reboot/.test(l)));
	assert.match(system.lines[0], /installs the available package updates on the server: 1 at the last check.*held back/);
});

test('versionDiff splits at the last separator before the first difference', () => {
	assert.deepEqual(m.versionDiff('1.26.1-1~bookworm', '1.26.2-1~bookworm'), { common: '1.26.', installed: '1-1~bookworm', candidate: '2-1~bookworm' });
	assert.deepEqual(m.versionDiff('8.4.10-1', '8.4.11-1'), { common: '8.4.', installed: '10-1', candidate: '11-1' });
	assert.deepEqual(m.versionDiff('1:10.11.6-0+deb12u1', '1:10.11.11-0+deb12u1'), { common: '1:10.11.', installed: '6-0+deb12u1', candidate: '11-0+deb12u1' });
	assert.deepEqual(m.versionDiff('2.0', '3.0'), { common: '', installed: '2.0', candidate: '3.0' });
	assert.deepEqual(m.versionDiff('1.0', '1.0.1'), { common: '1.', installed: '0', candidate: '0.1' });
	assert.deepEqual(m.versionDiff('1.0', '1.0'), { common: '1.0', installed: '', candidate: '' });
});

test('dashboardUpdates counts pending packages and links to the tab that has them', () => {
	assert.deepEqual(m.dashboardUpdates(null, null), { text: 'Packages have not been checked yet', pending: 0, href: '/updates' });
	assert.deepEqual(m.dashboardUpdates(status(0), status(0)), { text: 'Packages are up to date', pending: 0, href: '/updates' });
	assert.deepEqual(m.dashboardUpdates(status(3), status(12)), { text: '12 packages can be upgraded, 3 of them LEMP', pending: 12, href: '/updates' });
	assert.deepEqual(m.dashboardUpdates(status(0), status(5)), { text: '5 system packages can be upgraded', pending: 5, href: '/updates?tab=system' });
	assert.deepEqual(m.dashboardUpdates(status(2), { updates: [], stale: true }), { text: '2 LEMP packages can be upgraded', pending: 2, href: '/updates' });
	assert.equal(m.dashboardUpdates(status(1), status(1)).text, '1 package can be upgraded, 1 of them LEMP');
});

test('hasAdvisories returns true only when findings or EOL notices exist', () => {
	const empty = {
		feed_generated_at: '2026-12-17T00:00:00Z',
		checked_at: '2026-12-17T00:00:00Z',
		stale: false,
		summary: { critical: 0, high: 0, medium: 0, low: 0, kev: 0, eol: 0, fix_available: 0 },
		findings: [],
		eol: []
	};
	assert.equal(m.hasAdvisories(undefined), false);
	assert.equal(m.hasAdvisories(null), false);
	assert.equal(m.hasAdvisories(empty), false);
	assert.equal(m.hasAdvisories({ ...empty, findings: [{ component: 'nginx', package: 'nginx', installed: '1.26.0', id: 'CVE-2026-1', severity: 'high', status: 'fix_available' }] }), true);
	assert.equal(m.hasAdvisories({ ...empty, eol: [{ component: 'php', package: 'php8.1-fpm', branch: '8.1', installed: '8.1.30', eol_date: '2025-12-31' }] }), true);
});

test('advisorySummaryBadges formats only non-zero counts in priority order', () => {
	assert.deepEqual(
		m.advisorySummaryBadges({ critical: 1, high: 2, medium: 0, low: 3, kev: 1, eol: 1, fix_available: 2 }),
		[
			{ key: 'critical', count: 1, label: '1 Critical' },
			{ key: 'high', count: 2, label: '2 High' },
			{ key: 'kev', count: 1, label: '1 KEV' },
			{ key: 'eol', count: 1, label: '1 EOL' },
			{ key: 'low', count: 3, label: '3 Low' }
		]
	);
	assert.deepEqual(
		m.advisorySummaryBadges({ critical: 0, high: 0, medium: 0, low: 0, kev: 0, eol: 0, fix_available: 0 }),
		[]
	);
});

test('advisoryStatusLabel and formatAdvisorySeverity map values cleanly', () => {
	assert.equal(m.advisoryStatusLabel('fix_available'), 'Fix available');
	assert.equal(m.advisoryStatusLabel('no_fix_yet'), 'No fix yet');
	assert.equal(m.advisoryStatusLabel('eol_branch'), 'EOL');
	assert.equal(m.formatAdvisorySeverity('critical'), 'Critical');
	assert.equal(m.formatAdvisorySeverity('HIGH'), 'High');
	assert.equal(m.formatAdvisorySeverity(''), 'Unknown');
});

test('groupAdvisoryFindings groups by component+package and sorts by severity and KEV', () => {
	const groups = m.groupAdvisoryFindings([
		{ component: 'redis', package: 'redis-server', installed: '7.0.15', id: 'CVE-2026-200', severity: 'medium', status: 'no_fix_yet' },
		{ component: 'nginx', package: 'nginx', installed: '1.26.0', id: 'CVE-2026-102', severity: 'high', status: 'fix_available' },
		{ component: 'nginx', package: 'nginx', installed: '1.26.0', id: 'CVE-2026-101', severity: 'critical', kev: true, fixed: '1.26.4', status: 'fix_available' },
		{ component: 'nginx', package: 'nginx', installed: '1.26.0', id: 'CVE-2026-100', severity: 'critical', kev: false, fixed: '1.26.4', status: 'fix_available' }
	]);
	assert.equal(groups.length, 2);
	assert.equal(groups[0].component, 'nginx');
	assert.deepEqual(groups[0].findings.map((f) => f.id), ['CVE-2026-101', 'CVE-2026-100', 'CVE-2026-102']);
	assert.equal(groups[1].component, 'redis');
	assert.deepEqual(groups[1].findings.map((f) => f.id), ['CVE-2026-200']);
});

test('formatAdvisoryComponent formats known core components and falls back otherwise', () => {
	assert.equal(m.formatAdvisoryComponent('php'), 'PHP');
	assert.equal(m.formatAdvisoryComponent('mariadb'), 'MariaDB');
	assert.equal(m.formatAdvisoryComponent('mysql'), 'MySQL');
	assert.equal(m.formatAdvisoryComponent('nginx'), 'Nginx');
	assert.equal(m.formatAdvisoryComponent('redis'), 'Redis');
	assert.equal(m.formatAdvisoryComponent('openssl'), 'OpenSSL');
	assert.equal(m.formatAdvisoryComponent('PHP'), 'PHP');
	assert.equal(m.formatAdvisoryComponent('custom-pkg'), 'custom-pkg');
});
