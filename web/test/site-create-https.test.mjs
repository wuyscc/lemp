import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let helper;
let schemas;
let apiClient;

before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	helper = await server.ssrLoadModule('/src/lib/site-create.ts');
	schemas = await server.ssrLoadModule('/src/lib/schemas/sites.ts');
	apiClient = await server.ssrLoadModule('/src/lib/api/client.ts');
});

after(async () => {
	await server?.close();
});

const now = new Date('2026-12-14T12:00:00Z');
const makeCert = (overrides = {}) => ({
	domain: 'example.com',
	source: 'acme',
	names: ['example.com'],
	issuer: "Let's Encrypt",
	serial: '123',
	fingerprint: 'abc',
	not_before: '2026-11-01T00:00:00Z',
	not_after: '2027-02-01T00:00:00Z',
	days_left: 49,
	status: 'valid',
	...overrides
});

const siteRules = {
	domain_pattern: '[a-z0-9-]+(?:\\.[a-z0-9-]+)+',
	max_domain_len: 253,
	root_pattern: '^[a-z0-9_-]+$',
	url_path_pattern: '^/.*$',
	url_pattern: '^https?://.*$',
	max_redirects: 20,
	auth_user_pattern: '^[a-z0-9_-]+$',
	auth_password: { min: 8, max: 72 },
	monitor_path_pattern: '^/.*$'
};

function createFakeClock() {
	let nextId = 1;
	const timers = new Map();
	return {
		setTimeout(fn, ms) {
			const id = nextId++;
			timers.set(id, { fn, ms });
			return id;
		},
		clearTimeout(id) {
			timers.delete(id);
		},
		pendingCount() {
			return timers.size;
		},
		async flushNext() {
			const first = timers.entries().next();
			if (first.done) return false;
			const [id, entry] = first.value;
			timers.delete(id);
			entry.fn();
			await Promise.resolve();
			await Promise.resolve();
			return true;
		}
	};
}

test('evaluateExistingCert returns none when absent or domain empty', () => {
	assert.deepEqual(helper.evaluateExistingCert(null, 'example.com', { serveWWW: false, preset: 'php', now }), { kind: 'none' });
	assert.deepEqual(helper.evaluateExistingCert(makeCert(), '', { serveWWW: false, preset: 'php', now }), { kind: 'none' });
});

test('evaluateExistingCert accepts valid or expiring certificates covering required names', () => {
	const acme = makeCert({ names: ['example.com', 'www.example.com'] });
	assert.deepEqual(helper.evaluateExistingCert(acme, 'example.com', { serveWWW: true, preset: 'php', now }), {
		kind: 'usable',
		cert: acme,
		coversWWW: true
	});

	const expiringCustom = makeCert({ source: 'custom', status: 'expiring', names: ['example.com'] });
	assert.deepEqual(helper.evaluateExistingCert(expiringCustom, 'example.com', { serveWWW: false, preset: 'static', now }), {
		kind: 'usable',
		cert: expiringCustom,
		coversWWW: false
	});

	// WordPress/Laravel presets still consider a domain-only cert usable.
	assert.deepEqual(helper.evaluateExistingCert(expiringCustom, 'example.com', { serveWWW: true, preset: 'wordpress', now }), {
		kind: 'usable',
		cert: expiringCustom,
		coversWWW: false
	});
});

test('evaluateExistingCert distinguishes acme_unusable vs custom_unusable for validity and www', () => {
	const expiredAcme = makeCert({ status: 'expired', not_after: '2026-12-01T00:00:00Z' });
	assert.equal(helper.evaluateExistingCert(expiredAcme, 'example.com', { serveWWW: false, preset: 'php', now }).kind, 'acme_unusable');
	assert.equal(helper.evaluateExistingCert(expiredAcme, 'example.com', { serveWWW: false, preset: 'php', now }).reason, 'validity');

	const notYetCustom = makeCert({ source: 'custom', not_before: '2026-12-20T00:00:00Z' });
	const resNotYet = helper.evaluateExistingCert(notYetCustom, 'example.com', { serveWWW: false, preset: 'php', now });
	assert.equal(resNotYet.kind, 'custom_unusable');
	assert.equal(resNotYet.reason, 'validity');

	const noWWWCustom = makeCert({ source: 'custom', names: ['example.com'] });
	const resWWW = helper.evaluateExistingCert(noWWWCustom, 'example.com', { serveWWW: true, preset: 'static', now });
	assert.equal(resWWW.kind, 'custom_unusable');
	assert.equal(resWWW.reason, 'www');
});

test('siteCreateHTTPSBody chooses ssl, lets_encrypt, or empty object', () => {
	const usable = { kind: 'usable', cert: makeCert(), coversWWW: false };
	const unusableCustom = { kind: 'custom_unusable', cert: makeCert({ source: 'custom' }), reason: 'validity' };
	const unusableAcme = { kind: 'acme_unusable', cert: makeCert(), reason: 'validity' };

	assert.deepEqual(helper.siteCreateHTTPSBody({ enableHTTPS: false, email: 'a@example.com', certState: usable }), {});
	assert.deepEqual(helper.siteCreateHTTPSBody({ enableHTTPS: true, email: '', certState: usable }), { ssl: true });
	assert.deepEqual(helper.siteCreateHTTPSBody({ enableHTTPS: true, email: 'a@example.com', certState: unusableCustom }), {});
	assert.deepEqual(helper.siteCreateHTTPSBody({ enableHTTPS: true, email: ' a@example.com ', certState: unusableAcme }), {
		lets_encrypt: { email: 'a@example.com' }
	});
	assert.deepEqual(helper.siteCreateHTTPSBody({ enableHTTPS: true, email: 'a@example.com', certState: { kind: 'none' } }), {
		lets_encrypt: { email: 'a@example.com' }
	});
});

test('createSiteSchema skips email validation when use_existing_cert is true', () => {
	const schema = schemas.createSiteSchema(siteRules);
	const base = {
		domain: 'example.com',
		user: '',
		php_version: '8.3',
		root: '',
		enable_https: true,
		use_existing_cert: true,
		https_email: '',
		redirects: [],
		auth_enabled: false,
		auth_user: '',
		auth_password: ''
	};
	assert.equal(schema.safeParse(base).success, true);
	assert.equal(schema.safeParse({ ...base, use_existing_cert: false }).success, false);
	assert.equal(schema.safeParse({ ...base, use_existing_cert: false, https_email: 'admin@example.com' }).success, true);
});

test('preset helpers and late acmeEmail backfill work as expected', () => {
	assert.deepEqual(helper.availablePresets(null), [{ value: 'static', label: 'Static' }]);
	assert.deepEqual(helper.availablePresets([]), [{ value: 'static', label: 'Static' }]);
	assert.deepEqual(
		helper.availablePresets(['8.3']).map((p) => p.value),
		['static', 'php', 'wordpress', 'laravel']
	);
	assert.equal(helper.defaultPreset(null), 'static');
	assert.equal(helper.defaultPreset(['8.3']), 'php');
	assert.equal(helper.resolveSelectedPHP('php', '', ['8.3', '8.2']), '8.3');
	assert.equal(helper.resolveSelectedPHP('static', '', ['8.3', '8.2']), '');

	assert.equal(helper.backfillACMEEmail('ops@example.com', '', true), 'ops@example.com');
	assert.equal(helper.backfillACMEEmail('ops@example.com', 'custom@example.com', true), null);
	assert.equal(helper.backfillACMEEmail('ops@example.com', '', false), null);
	assert.equal(helper.backfillACMEEmail('', '', true), null);
});

test('buildSiteCreateRequest builds direct and installer payloads uniformly', () => {
	const direct = helper.buildSiteCreateRequest({
		preset: 'php',
		domain: 'example.com',
		user: 'web',
		selectedPHP: '8.3',
		root: 'public',
		redirects: [],
		auth_enabled: true,
		auth_user: 'admin',
		auth_password: 'secretpassword',
		serveWWW: true,
		createDB: true,
		databaseAvailable: true,
		dbName: ' app_db ',
		dbUser: ' app_user ',
		enableHTTPS: true,
		email: 'ops@example.com',
		certState: { kind: 'none' }
	});
	assert.equal(direct.kind, 'site');
	assert.deepEqual(direct.body, {
		domain: 'example.com',
		user: 'web',
		php_version: '8.3',
		root: 'public',
		redirects: [],
		basic_auth: { user: 'admin', password: 'secretpassword' },
		www: true,
		db: true,
		db_name: 'app_db',
		db_user: 'app_user',
		lets_encrypt: { email: 'ops@example.com' }
	});

	const wp = helper.buildSiteCreateRequest({
		preset: 'wordpress',
		domain: 'blog.example.com',
		selectedPHP: '8.3',
		user: '',
		createDB: false,
		databaseAvailable: true,
		dbName: 'wp_db',
		dbUser: '',
		enableHTTPS: true,
		email: '',
		certState: { kind: 'usable', cert: makeCert(), coversWWW: false }
	});
	assert.equal(wp.kind, 'tool');
	assert.equal(wp.tool, 'wp_install');
	assert.deepEqual(wp.body, {
		domain: 'blog.example.com',
		php: '8.3',
		user: undefined,
		db_name: 'wp_db',
		ssl: true
	});

	const laravel = helper.buildSiteCreateRequest({
		preset: 'laravel',
		domain: 'app.example.com',
		selectedPHP: '8.4',
		user: 'app',
		createDB: true,
		databaseAvailable: true,
		dbName: '',
		dbUser: '',
		enableHTTPS: false,
		email: '',
		certState: { kind: 'none' }
	});
	assert.equal(laravel.kind, 'tool');
	assert.equal(laravel.tool, 'laravel_new');
	assert.deepEqual(laravel.body, {
		domain: 'app.example.com',
		php: '8.4',
		user: 'app',
		db: true
	});
});

test('installer validation and error mapping map domain, email, and db fields', () => {
	assert.deepEqual(
		helper.validateInstallerInputs({
			domain: 'INVALID',
			enableHTTPS: true,
			canUseExistingCert: false,
			email: 'ops@example.com',
			rules: siteRules
		}),
		{ ok: false, domainError: 'must be a lowercase domain such as example.com', emailError: '' }
	);

	assert.deepEqual(
		helper.validateInstallerInputs({
			domain: 'example.com',
			enableHTTPS: true,
			canUseExistingCert: false,
			email: 'bad-email',
			rules: siteRules
		}),
		{ ok: false, domainError: '', emailError: 'Enter an email address with a lowercase domain.' }
	);

	const domainErr = new apiClient.ApiError(422, 'validation', 'invalid', [{ field: 'domain', message: 'already exists' }]);
	assert.deepEqual(helper.mapInstallerError(domainErr), {
		domainError: 'already exists',
		emailError: '',
		dbErrors: {},
		generalError: ''
	});

	const dbErr = new apiClient.ApiError(422, 'validation', 'invalid', [{ field: 'db_name', message: 'taken' }]);
	assert.deepEqual(helper.mapInstallerError(dbErr), {
		domainError: '',
		emailError: '',
		dbErrors: { db_name: 'taken' },
		generalError: ''
	});

	assert.equal(helper.createdSitePath(42, true, false), '/sites/42?tab=network');
	assert.equal(helper.createdSitePath(42, true, true), '/sites/42');
});

test('createCertLookupController debounces, caches, and cancels stale requests', async () => {
	const clock = createFakeClock();
	const resolvers = new Map();
	let calls = 0;

	const ctrl = helper.createCertLookupController({
		rules: siteRules,
		debounceMs: 250,
		setTimeout: clock.setTimeout,
		clearTimeout: clock.clearTimeout,
		fetchCert: (domain) => {
			calls++;
			return new Promise((resolve, reject) => {
				resolvers.set(domain, { resolve, reject });
			});
		}
	});

	// Invalid domain does not schedule a lookup.
	ctrl.update({ open: true, domain: 'bad' });
	assert.equal(clock.pendingCount(), 0);
	assert.equal(ctrl.snapshot().checking, false);

	// Valid domain schedules a debounced lookup; changing domain before debounce cancels old timer.
	ctrl.update({ open: true, domain: 'first.com' });
	assert.equal(clock.pendingCount(), 1);
	assert.equal(ctrl.snapshot().checking, true);

	ctrl.update({ open: true, domain: 'second.com' });
	assert.equal(clock.pendingCount(), 1);

	await clock.flushNext();
	assert.equal(calls, 1);
	assert.equal(resolvers.has('first.com'), false);
	assert.equal(resolvers.has('second.com'), true);

	// Start a third domain while second.com is still in-flight; second.com resolution must be ignored.
	ctrl.update({ open: true, domain: 'third.com' });
	await clock.flushNext();
	assert.equal(calls, 2);

	resolvers.get('second.com').resolve(makeCert({ domain: 'second.com', names: ['second.com'] }));
	await Promise.resolve();
	assert.equal(ctrl.snapshot().lookup, null);

	const thirdCert = makeCert({ domain: 'third.com', names: ['third.com'] });
	resolvers.get('third.com').resolve(thirdCert);
	await Promise.resolve();
	assert.equal(ctrl.snapshot().checking, false);
	assert.deepEqual(ctrl.certFor('third.com'), thirdCert);

	// Updating with the same cached domain does not re-fetch.
	ctrl.update({ open: true, domain: 'third.com' });
	assert.equal(calls, 2);
	assert.equal(clock.pendingCount(), 0);

	// Closing cancels pending work.
	ctrl.update({ open: true, domain: 'fourth.com' });
	assert.equal(clock.pendingCount(), 1);
	ctrl.update({ open: false, domain: 'fourth.com' });
	assert.equal(clock.pendingCount(), 0);
	assert.equal(ctrl.snapshot().checking, false);
});
