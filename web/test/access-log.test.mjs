import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let m;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	m = await server.ssrLoadModule('/src/lib/access-log.ts');
});
after(async () => {
	await server?.close();
});

const line = (o) => JSON.stringify({ time: '2026-12-13T10:20:30+01:00', host: 'a.example.com', remote_addr: '1.2.3.4', method: 'GET', uri: '/', status: 200, bytes: 512, request_time: 0.012, ...o });

test('parses a meow_json line', () => {
	const e = m.parseAccessLine(line({ status: '404', uri: '/x' }));
	assert.equal(e.status, 404);
	assert.equal(e.uri, '/x');
	assert.equal(e.host, 'a.example.com');
	assert.equal(m.clockTime(e.time), '10:20:30');
	assert.equal(m.dayOf(e.time), '2026-12-13');
});

test('other lines stay raw', () => {
	assert.equal(m.parseAccessLine('2026/12/13 10:00:00 [error] 1#1: boom'), null);
	assert.equal(m.parseAccessLine('{not json'), null);
	assert.equal(m.parseAccessLine('{"a":1}'), null);
	assert.equal(m.looksLikeAccessLog(['plain text', 'more']), false);
	assert.equal(m.looksLikeAccessLog([line({}), line({}), 'junk']), true);
	assert.equal(m.looksLikeAccessLog([]), false);
});

test('filters by status class and method', () => {
	const es = [line({ status: 200 }), line({ status: 404 }), line({ status: 503, method: 'POST' })].map(m.parseAccessLine);
	assert.equal(m.filterEntries(es, 'all', '').length, 3);
	assert.equal(m.filterEntries(es, '4xx', '').length, 1);
	assert.equal(m.filterEntries(es, '5xx', 'POST').length, 1);
	assert.equal(m.filterEntries(es, '2xx', 'POST').length, 0);
});

test('formats sizes', () => {
	assert.equal(m.humanBytes(10), '10 B');
	assert.equal(m.humanBytes(2048), '2.0 KB');
});
