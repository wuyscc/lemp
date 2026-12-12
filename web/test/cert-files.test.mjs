import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let m;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	m = await server.ssrLoadModule('/src/lib/cert-files.ts');
});
after(async () => {
	await server?.close();
});

const cert = '-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n';
const key = '-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----\n';

test('accepts a plain PEM certificate and key', () => {
	assert.equal(m.checkCertFile('cert', 'chain.pem', cert.length, cert), '');
	assert.equal(m.checkCertFile('cert', 'site.CRT', cert.length, cert + cert), '');
	assert.equal(m.checkCertFile('key', 'site.key', key.length, key), '');
});

test('refuses the wrong extension, executables and double extensions', () => {
	assert.match(m.checkCertFile('cert', 'shell.php', 10, cert), /must be/);
	assert.match(m.checkCertFile('key', 'run.sh', 10, key), /must be/);
	assert.match(m.checkCertFile('cert', 'a.php.pem', cert.length, cert), /executable extension/);
	assert.match(m.checkCertFile('cert', 'a.pem', 10, '#!/bin/sh\n' + cert), /executable/);
	assert.match(m.checkCertFile('cert', 'a.pem', 10, cert + '<?php system($_GET[1]); ?>'), /executable/);
	assert.match(m.checkCertFile('cert', 'a.pem', 10, '\u0000ELF' + cert), /plain text/);
});

test('refuses empty, oversized and non-PEM files', () => {
	assert.match(m.checkCertFile('cert', 'a.pem', 0, ''), /empty/);
	assert.match(m.checkCertFile('key', 'a.key', 17 << 10, key), /larger/);
	assert.match(m.checkCertFile('cert', 'a.pem', 5, 'hello'), /No PEM block/);
});

test('keeps certificates and keys apart', () => {
	assert.match(m.checkCertFile('cert', 'a.pem', 10, cert + key), /only CERTIFICATE/);
	assert.match(m.checkCertFile('key', 'a.pem', 10, cert), /exactly one private key/);
	assert.match(m.checkCertFile('key', 'a.key', 10, key + key), /exactly one/);
	const enc = '-----BEGIN ENCRYPTED PRIVATE KEY-----\nx\n-----END ENCRYPTED PRIVATE KEY-----\n';
	assert.match(m.checkCertFile('key', 'a.key', 10, enc), /encrypted/);
});
