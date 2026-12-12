import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let www;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	www = await server.ssrLoadModule('/src/lib/www.ts');
});
after(async () => {
	await server?.close();
});

test('DNS status reads as a short line per lookup result', () => {
	assert.deepEqual(www.wwwDNSHint('example.com', 'resolves'), { text: 'www.example.com resolves', tone: 'ok' });
	assert.deepEqual(www.wwwDNSHint('example.com', 'missing'), { text: 'No DNS record for www.example.com', tone: 'warn' });
	assert.deepEqual(www.wwwDNSHint('example.com', 'unknown'), { text: 'Could not check DNS', tone: 'muted' });
	assert.equal(www.wwwDNSHint('example.com', undefined).text, 'Could not check DNS');
});

test('certificate coverage matches exact names and one-label wildcards', () => {
	assert.ok(www.certificateCovers(['example.com', 'www.example.com'], 'www.example.com'));
	assert.ok(www.certificateCovers(['*.example.com'], 'www.example.com'));
	assert.ok(www.certificateCovers(['WWW.Example.com'], 'www.example.com'));
	assert.ok(!www.certificateCovers(['example.com'], 'www.example.com'));
	assert.ok(!www.certificateCovers(['*.other.com'], 'www.example.com'));
});

test('certificate note appears only over HTTPS with a certificate lacking www', () => {
	assert.match(www.wwwCertificateNote('example.com', false, true, ['example.com']), /does not cover www\.example\.com/);
	assert.equal(www.wwwCertificateNote('example.com', false, true, ['example.com', 'www.example.com']), '');
	assert.equal(www.wwwCertificateNote('example.com', false, true, ['*.example.com']), '');
	assert.equal(www.wwwCertificateNote('example.com', false, false, ['example.com']), '', 'HTTPS off');
	assert.equal(www.wwwCertificateNote('example.com', false, true, undefined), '', 'no certificate');
	assert.equal(www.wwwCertificateNote('example.com', true, true, ['example.com']), '', 'www already on');
});

test('skipped message appears only when www was left out, and says what to do', () => {
	assert.equal(www.wwwSkippedMessage('example.com', false), '');
	assert.equal(www.wwwSkippedMessage('example.com', undefined), '');
	const cert = www.wwwSkippedMessage('example.com', true);
	assert.match(cert, /^www\.example\.com was left out: it has no DNS record\. Add the record, then turn www on/);
	assert.match(cert, /turn HTTPS off first and set it up again afterwards/);
	const enable = www.wwwSkippedMessage('example.com', true, 'enable');
	assert.doesNotMatch(enable, /HTTPS/);
	assert.match(www.wwwSkippedMessage(undefined, true), /^The www alias was left out/);
});

test('re-enable message prefers the skipped notice, then the server notice', () => {
	assert.equal(www.enableWWWMessage(null), '');
	assert.equal(www.enableWWWMessage({ domain: 'example.com' }), '');
	assert.match(www.enableWWWMessage({ domain: 'example.com', www_skipped: true }), /^www\.example\.com was left out/);
	assert.equal(www.enableWWWMessage({ domain: 'example.com', www_notice: 'checked nothing' }), 'checked nothing');
});

test('add-site choice maps to the create body', () => {
	assert.deepEqual(www.WWW_CHOICES.map((c) => c.value), ['auto', 'include', 'omit']);
	assert.equal(www.WWW_CHOICES[0].label, 'Detect from DNS');
	assert.equal(www.wwwChoiceBody('auto'), null);
	assert.equal(www.wwwChoiceBody('include'), true);
	assert.equal(www.wwwChoiceBody('omit'), false);
});
