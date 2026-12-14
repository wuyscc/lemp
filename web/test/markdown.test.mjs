import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let md;

before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	md = await server.ssrLoadModule('/src/lib/markdown.ts');
});

after(async () => {
	await server?.close();
});

test('parseMarkdown parses git-cliff release notes with headings, wrapped list items, bold, and code', () => {
	const src = [
		'## v0.17.0 - 2026-12-14',
		'',
		'### Features',
		'- **panel:** Reuse stored acme email and enable existing ssl',
		'  certs on new sites',
		'- Add `meow ssl` confirmation',
		'',
		'### Fixes',
		'- **helper:** Wire live php inventory across serving'
	].join('\n');

	const blocks = md.parseMarkdown(src);
	assert.equal(blocks.length, 5);
	assert.deepEqual(blocks[0], {
		type: 'heading',
		level: 2,
		inlines: [{ type: 'text', value: 'v0.17.0 - 2026-12-14' }]
	});
	assert.deepEqual(blocks[1], {
		type: 'heading',
		level: 3,
		inlines: [{ type: 'text', value: 'Features' }]
	});
	assert.equal(blocks[2].type, 'list');
	assert.equal(blocks[2].ordered, false);
	assert.deepEqual(blocks[2].items[0], [
		{ type: 'strong', children: [{ type: 'text', value: 'panel:' }] },
		{ type: 'text', value: ' Reuse stored acme email and enable existing ssl certs on new sites' }
	]);
	assert.deepEqual(blocks[2].items[1], [
		{ type: 'text', value: 'Add ' },
		{ type: 'code', value: 'meow ssl' },
		{ type: 'text', value: ' confirmation' }
	]);
});

test('parseMarkdown handles fenced code, quotes, ordered lists, hr, and safe links only', () => {
	const src = [
		'> Note with *emphasis* and [docs](https://example.com/docs)',
		'',
		'1. First',
		'2. Second [bad](javascript:alert(1))',
		'',
		'---',
		'',
		'```sh',
		'meow update',
		'```'
	].join('\n');

	const blocks = md.parseMarkdown(src);
	assert.deepEqual(blocks[0], {
		type: 'quote',
		inlines: [
			{ type: 'text', value: 'Note with ' },
			{ type: 'em', children: [{ type: 'text', value: 'emphasis' }] },
			{ type: 'text', value: ' and ' },
			{ type: 'link', label: 'docs', href: 'https://example.com/docs' }
		]
	});
	assert.equal(blocks[1].type, 'list');
	assert.equal(blocks[1].ordered, true);
	assert.deepEqual(blocks[1].items[1], [
		{ type: 'text', value: 'Second [bad](javascript:alert(1))' }
	]);
	assert.deepEqual(blocks[2], { type: 'hr' });
	assert.deepEqual(blocks[3], { type: 'code', lang: 'sh', text: 'meow update' });
});
