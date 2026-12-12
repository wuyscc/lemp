import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let mod;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	mod = await server.ssrLoadModule('/src/lib/nginx-files.ts');
});
after(async () => {
	await server?.close();
});

test('groups top-level configs as sites and snippets/ files as snippets, sorted', () => {
	const g = mod.groupNginxFiles([{ name: 'snippets/b.conf' }, { name: 'z.conf' }, { name: 'snippets/a.conf' }, { name: 'a.conf' }]);
	assert.deepEqual(g.sites.map((f) => f.name), ['a.conf', 'z.conf']);
	assert.deepEqual(g.snippets.map((f) => f.name), ['snippets/a.conf', 'snippets/b.conf']);
});

test('shortNginxName drops only the snippets prefix', () => {
	assert.equal(mod.shortNginxName('snippets/x.conf'), 'x.conf');
	assert.equal(mod.shortNginxName('site.conf'), 'site.conf');
});

test('dirty detection: none open, unchanged, edited, new file typed into', () => {
	assert.equal(mod.isNginxDirty(null, 'x'), false);
	assert.equal(mod.isNginxDirty({ original: 'a', isNew: false }, 'a'), false);
	assert.equal(mod.isNginxDirty({ original: 'a', isNew: false }, 'ab'), true);
	assert.equal(mod.isNginxDirty({ original: '', isNew: true }, ''), false);
	assert.equal(mod.isNginxDirty({ original: '', isNew: true }, 'x'), true);
});

test('save shortcut needs mod+s and nothing else', () => {
	const k = (o) => ({ key: 's', metaKey: false, ctrlKey: false, altKey: false, shiftKey: false, ...o });
	assert.equal(mod.isSaveShortcut(k({ metaKey: true })), true);
	assert.equal(mod.isSaveShortcut(k({ ctrlKey: true, key: 'S' })), true);
	assert.equal(mod.isSaveShortcut(k({})), false);
	assert.equal(mod.isSaveShortcut(k({ ctrlKey: true, shiftKey: true })), false);
	assert.equal(mod.isSaveShortcut(k({ ctrlKey: true, key: 'a' })), false);
});
