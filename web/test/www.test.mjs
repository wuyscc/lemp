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

test('certificate note says a new certificate is needed only over HTTPS with a certificate', () => {
	assert.equal(www.wwwCertificateNote('example.com', true, true, true), '');
	assert.match(www.wwwCertificateNote('example.com', false, true, true), /needs a new certificate that covers it/);
	const plain = www.wwwCertificateNote('example.com', false, false, true);
	assert.match(plain, /must cover www\.example\.com/);
	assert.doesNotMatch(plain, /new certificate/);
	assert.match(www.wwwCertificateNote('example.com', false, true, false), /must cover/);
});

test('skipped message appears only when www was left out', () => {
	assert.equal(www.wwwSkippedMessage('example.com', false), '');
	assert.equal(www.wwwSkippedMessage('example.com', undefined), '');
	assert.equal(
		www.wwwSkippedMessage('example.com', true),
		"www.example.com was left out: it has no DNS record. Add the record, then turn www back on in the site's network settings."
	);
	assert.match(www.wwwSkippedMessage(undefined, true), /^The www alias was left out/);
});
