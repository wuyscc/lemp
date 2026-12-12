import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let mod;
before(async () => {
	server = await createServer({ server: { middlewareMode: true, ws: false }, appType: 'custom' });
	mod = await server.ssrLoadModule('/src/lib/shortcut.ts');
});
after(async () => {
	await server?.close();
});

test('mod maps to the command key on macOS', () => {
	const label = mod.formatShortcut('mod+k', true);
	assert.deepEqual(label.parts, ['⌘', 'K']);
	assert.equal(label.text, '⌘K');
});

test('mod maps to Ctrl elsewhere', () => {
	const label = mod.formatShortcut('mod+k', false);
	assert.deepEqual(label.parts, ['Ctrl', 'K']);
	assert.equal(label.text, 'Ctrl K');
});

test('modifiers and named keys format per platform', () => {
	assert.equal(mod.formatShortcut('shift+alt+enter', true).text, '⇧⌥↵');
	assert.equal(mod.formatShortcut('shift+alt+enter', false).text, 'Shift Alt ↵');
	assert.equal(mod.formatShortcut('esc', false).text, 'Esc');
});

test('unknown multi-character keys pass through and blanks are ignored', () => {
	assert.deepEqual(mod.formatShortcut('mod+F5', false).parts, ['Ctrl', 'F5']);
	assert.deepEqual(mod.formatShortcut('mod++k', false).parts, ['Ctrl', 'K']);
	assert.deepEqual(mod.formatShortcut('', false).parts, []);
});

test('platform detection recognises Apple platforms and is safe without navigator', () => {
	assert.equal(mod.isMacPlatform('MacIntel'), true);
	assert.equal(mod.isMacPlatform('iPhone'), true);
	assert.equal(mod.isMacPlatform('Win32'), false);
	assert.equal(mod.isMacPlatform(undefined), false);

	const original = Object.getOwnPropertyDescriptor(globalThis, 'navigator');
	try {
		Object.defineProperty(globalThis, 'navigator', { value: undefined, configurable: true });
		assert.equal(mod.detectMac(), false);
		Object.defineProperty(globalThis, 'navigator', { value: { platform: 'MacIntel' }, configurable: true });
		assert.equal(mod.detectMac(), true);
		Object.defineProperty(globalThis, 'navigator', { value: { platform: 'Linux x86_64' }, configurable: true });
		assert.equal(mod.detectMac(), false);
	} finally {
		if (original) Object.defineProperty(globalThis, 'navigator', original);
		else delete globalThis.navigator;
	}
});
