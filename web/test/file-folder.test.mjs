import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
import { createServer } from 'vite';

let server;
let createFileFolderController;
let canEditFile;
let ApiError;
let MAX_UPLOAD_BYTES;
let MAX_EDIT_BYTES;

before(async () => {
	server = await createServer({
		server: { middlewareMode: true, ws: false },
		appType: 'custom'
	});
	({ createFileFolderController, canEditFile } = await server.ssrLoadModule('/src/lib/file-folder.ts'));
	({ ApiError } = await server.ssrLoadModule('/src/lib/api/client.ts'));
	({ MAX_UPLOAD_BYTES, MAX_EDIT_BYTES } = await server.ssrLoadModule('/src/lib/schemas/files.ts'));
});

after(async () => {
	await server?.close();
});

function deferred() {
	let resolve;
	let reject;
	const promise = new Promise((res, rej) => {
		resolve = res;
		reject = rej;
	});
	return { promise, resolve, reject };
}

function makeEntry(overrides = {}) {
	return {
		name: 'index.html',
		type: 'file',
		size: 128,
		mode: '0644',
		modified: '2026-12-15T00:00:00Z',
		...overrides
	};
}

test('drops stale listing responses on concurrent reloads and ignores results after dispose', async () => {
	const first = deferred();
	const second = deferred();
	let calls = 0;

	const controller = createFileFolderController({
		siteId: 7,
		path: 'public',
		listFiles: async () => {
			calls++;
			return calls === 1 ? first.promise : second.promise;
		}
	});

	const p1 = controller.reload();
	const p2 = controller.reload();

	second.resolve({ path: 'public', entries: [makeEntry({ name: 'fresh.php' })], truncated: false });
	await p2;

	assert.equal(controller.getState().loading, false);
	assert.deepEqual(
		controller.getState().listing?.entries.map((e) => e.name),
		['fresh.php']
	);

	// Stale first response arrives later and must be ignored.
	first.resolve({ path: 'public', entries: [makeEntry({ name: 'stale.php' })], truncated: false });
	await p1;

	assert.deepEqual(
		controller.getState().listing?.entries.map((e) => e.name),
		['fresh.php']
	);

	// Fast navigation unmounts and disposes the controller while a reload is in-flight.
	const third = deferred();
	let changes = 0;
	const navController = createFileFolderController({
		siteId: 7,
		path: 'other',
		listFiles: () => third.promise,
		onChange: () => {
			changes++;
		}
	});
	const p3 = navController.reload();
	const changesBeforeDispose = changes;
	navController.dispose();
	third.resolve({ path: 'other', entries: [makeEntry({ name: 'late.php' })], truncated: false });
	await p3;

	assert.equal(navController.getState().listing, null);
	assert.equal(changes, changesBeforeDispose);
});

test('upload checks MAX_UPLOAD_BYTES and pauses on exists until confirmed or cancelled', async () => {
	const calls = [];
	let reloads = 0;
	let conflictHandled = false;

	const controller = createFileFolderController({
		siteId: 3,
		path: 'assets',
		listFiles: async () => {
			reloads++;
			return { path: 'assets', entries: [], truncated: false };
		},
		uploadFiles: async (_siteId, body) => {
			const file = body.get('file');
			const overwrite = body.get('overwrite');
			calls.push({ name: file.name, overwrite, path: body.get('path') });
			if (file.name === 'exists.txt' && overwrite === 'false' && !conflictHandled) {
				throw new ApiError(409, 'exists', 'file already exists');
			}
		}
	});

	const tooBig = { name: 'huge.bin', size: MAX_UPLOAD_BYTES + 1 };
	const okFile = new File(['ok'], 'ok.txt', { type: 'text/plain' });
	const existing = new File(['new'], 'exists.txt', { type: 'text/plain' });
	const queuedAfter = new File(['later'], 'later.txt', { type: 'text/plain' });

	await controller.uploadAll([tooBig, okFile, existing, queuedAfter]);

	assert.equal(reloads, 1);
	assert.deepEqual(calls, [
		{ name: 'ok.txt', overwrite: 'false', path: 'assets' },
		{ name: 'exists.txt', overwrite: 'false', path: 'assets' }
	]);
	assert.match(controller.getState().error, /huge\.bin: larger than/);
	assert.equal(controller.getState().replace?.name, 'exists.txt');
	assert.equal(controller.getState().uploading, false);

	conflictHandled = true;
	await controller.confirmReplace();

	assert.equal(reloads, 2);
	assert.equal(controller.getState().replace, null);
	assert.equal(controller.getState().replaceError, '');
	assert.deepEqual(calls.at(-1), { name: 'exists.txt', overwrite: 'true', path: 'assets' });

	// Cancel/skip clears pending replace without another upload.
	conflictHandled = false;
	await controller.uploadAll([existing]);
	assert.equal(controller.getState().replace?.name, 'exists.txt');
	controller.cancelReplace();
	assert.equal(controller.getState().replace, null);
});

test('delete escalates not_empty to typed confirmation and sends recursive=true', async () => {
	const deleteQueries = [];
	let reloads = 0;
	const dir = makeEntry({ name: 'cache', type: 'dir', size: 0 });

	const controller = createFileFolderController({
		siteId: 11,
		path: 'var',
		listFiles: async () => {
			reloads++;
			return { path: 'var', entries: [], truncated: false };
		},
		deleteFiles: async (_siteId, query) => {
			deleteQueries.push(query);
			const params = new URLSearchParams(query);
			if (params.get('recursive') !== 'true') {
				throw new ApiError(409, 'not_empty', 'directory is not empty');
			}
		}
	});

	controller.startDelete(dir);
	assert.equal(controller.getState().canConfirmDelete, true);

	await controller.confirmDelete();
	assert.equal(deleteQueries.length, 1);
	assert.equal(controller.getState().needTyped, true);
	assert.equal(controller.getState().canConfirmDelete, false);
	assert.equal(controller.getState().toDelete?.name, 'cache');

	// Mismatched typed name must not submit.
	controller.setDeleteTyped('wrong');
	assert.equal(controller.getState().canConfirmDelete, false);
	await controller.confirmDelete();
	assert.equal(deleteQueries.length, 1);

	// Exact folder name enables recursive delete.
	controller.setDeleteTyped('cache');
	assert.equal(controller.getState().canConfirmDelete, true);
	await controller.confirmDelete();

	assert.equal(deleteQueries.length, 2);
	const params = new URLSearchParams(deleteQueries[1]);
	assert.equal(params.get('path'), 'var/cache');
	assert.equal(params.get('recursive'), 'true');
	assert.equal(controller.getState().toDelete, null);
	assert.equal(controller.getState().needTyped, false);
	assert.equal(reloads, 1);
});

test('editor rejects binary files and fences stale edit requests', async () => {
	const first = deferred();
	const second = deferred();
	const binEntry = makeEntry({ name: 'logo.png', size: 512 });
	const txtEntry = makeEntry({ name: 'robots.txt', size: 32 });

	const controller = createFileFolderController({
		siteId: 5,
		path: '',
		getFileContent: async (_siteId, filePath) => {
			if (filePath === 'logo.png') {
				throw new ApiError(415, 'binary', 'binary file');
			}
			if (filePath === 'slow.txt') return first.promise;
			return second.promise;
		}
	});

	assert.equal(canEditFile(makeEntry({ size: MAX_EDIT_BYTES })), true);
	assert.equal(canEditFile(makeEntry({ size: MAX_EDIT_BYTES + 1 })), false);
	assert.equal(canEditFile(makeEntry({ type: 'dir', size: 0 })), false);

	await controller.edit(binEntry);
	assert.equal(controller.getState().editing, null);
	assert.equal(controller.getState().opening, null);
	assert.equal(controller.getState().failedEdit?.name, 'logo.png');
	assert.equal(controller.getState().error, 'logo.png is not a text file and cannot be edited.');

	// editRequest fencing: opening a second file drops the late response of the first.
	const pSlow = controller.edit(makeEntry({ name: 'slow.txt' }));
	const pFast = controller.edit(txtEntry);
	second.resolve({
		path: 'robots.txt',
		content: 'User-agent: *\n',
		size: 14,
		mode: '0644',
		modified: '2026-12-15T00:00:00Z'
	});
	await pFast;
	first.resolve({
		path: 'slow.txt',
		content: 'stale',
		size: 5,
		mode: '0644',
		modified: '2026-12-15T00:00:00Z'
	});
	await pSlow;

	assert.equal(controller.getState().editing?.path, 'robots.txt');
	assert.equal(controller.getState().text, 'User-agent: *\n');
});

test('editor enforces two-click discardWarn when dirty and clears it on save', async () => {
	let saved = null;
	let reloads = 0;

	const controller = createFileFolderController({
		siteId: 9,
		path: 'conf',
		listFiles: async () => {
			reloads++;
			return { path: 'conf', entries: [], truncated: false };
		},
		getFileContent: async () => ({
			path: 'conf/app.env',
			content: 'APP_ENV=prod\n',
			size: 13,
			mode: '0644',
			modified: '2026-12-15T00:00:00Z'
		}),
		saveFileContent: async (_siteId, filePath, content) => {
			saved = { filePath, content };
		}
	});

	await controller.edit(makeEntry({ name: 'app.env' }));
	assert.equal(controller.getState().dirty, false);

	controller.setText('APP_ENV=local\n');
	assert.equal(controller.getState().dirty, true);
	assert.equal(controller.getState().discardWarn, false);

	// First close warns without closing.
	controller.closeEditor();
	assert.equal(controller.getState().discardWarn, true);
	assert.equal(controller.getState().editing?.path, 'conf/app.env');

	// Saving clears dirty and discardWarn, sets notice, and reloads.
	await controller.save();
	assert.deepEqual(saved, { filePath: 'conf/app.env', content: 'APP_ENV=local\n' });
	assert.equal(controller.getState().dirty, false);
	assert.equal(controller.getState().discardWarn, false);
	assert.equal(controller.getState().notice, 'Saved conf/app.env');
	assert.equal(reloads, 1);

	// Dirty again -> first close warns -> second close discards.
	controller.setText('APP_ENV=staging\n');
	controller.closeEditor();
	assert.equal(controller.getState().discardWarn, true);
	assert.notEqual(controller.getState().editing, null);

	controller.closeEditor();
	assert.equal(controller.getState().editing, null);
	assert.equal(controller.getState().discardWarn, false);
});
