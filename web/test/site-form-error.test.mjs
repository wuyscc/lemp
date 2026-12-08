import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let siteFormError;
let ApiError;

before(async () => {
	server = await createServer({
		server: { middlewareMode: true, ws: false },
		appType: 'custom'
	});
	({ siteFormError } = await server.ssrLoadModule('/src/lib/schemas/sites.ts'));
	({ ApiError } = await server.ssrLoadModule('/src/lib/api/client.ts'));
});

after(async () => {
	await server?.close();
});

const form = (data) => ({ id: 'f', valid: true, posted: false, errors: {}, data });
const rejected = (...fields) => new ApiError(422, 'validation_failed', 'validation failed', fields);
const notInstalled = { field: 'php_version', message: 'is not installed' };

test('a tab without the rejected PHP field names it and points to the PHP tab', () => {
	assert.equal(
		siteFormError(form({ status: 'active' }), rejected(notInstalled)),
		'validation failed: php_version is not installed. Fix it on the PHP tab.'
	);
});

test('the PHP tab shows the error on its own field, with no alert', () => {
	const f = form({ php_version: '8.5' });
	assert.equal(siteFormError(f, rejected(notInstalled)), '');
	assert.deepEqual(f.errors.php_version, ['is not installed']);
});

test('another hidden field is named without sending the user to the PHP tab', () => {
	assert.equal(
		siteFormError(form({ php_version: '8.3' }), rejected({ field: 'domain', message: 'cannot be changed' })),
		'validation failed: domain cannot be changed'
	);
});

test('an error without fields keeps its message', () => {
	assert.equal(siteFormError(form({}), new ApiError(502, 'helper_unavailable', 'helper is unavailable')), 'helper is unavailable');
});

const badRoot = { field: 'root', message: 'is invalid' };

test('the alert lists only the fields the form does not show', () => {
	const f = form({ status: 'active', root: '..' });
	assert.equal(
		siteFormError(f, rejected(badRoot, notInstalled)),
		'validation failed: php_version is not installed. Fix it on the PHP tab.'
	);
	assert.deepEqual(f.errors.root, ['is invalid']);
});

test('errors on shown fields only need no alert', () => {
	const f = form({ status: 'active', root: '..' });
	assert.equal(siteFormError(f, rejected(badRoot)), '');
	assert.deepEqual(f.errors.root, ['is invalid']);
});

test('user field error lands on the user input with no alert', () => {
	const f = form({ domain: 'a.test', user: 'shop' });
	assert.equal(siteFormError(f, rejected({ field: 'user', message: 'system user name is already taken' })), '');
	assert.deepEqual(f.errors.user, ['system user name is already taken']);
});
