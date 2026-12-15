import { ApiError } from '#lib/api/client.js';
import {
	deleteFiles,
	fmtSize,
	getFileContent,
	join,
	listFiles,
	saveFileContent,
	uploadFiles,
	type FileContent,
	type FileEntry,
	type FileListing
} from '#lib/api/files.js';
import { requestError } from '#lib/errors.js';
import { MAX_EDIT_BYTES, MAX_UPLOAD_BYTES } from '#lib/schemas/files.js';

export type FileFolderState = {
	listing: FileListing | null;
	loading: boolean;
	listError: string;
	error: string;
	notice: string;

	uploading: boolean;
	replace: File | null;
	replaceError: string;

	toDelete: FileEntry | null;
	typed: string;
	needTyped: boolean;
	deleting: boolean;
	deleteError: string;
	canConfirmDelete: boolean;

	editing: FileContent | null;
	opening: FileEntry | null;
	failedEdit: FileEntry | null;
	text: string;
	saving: boolean;
	editError: string;
	discardWarn: boolean;
	dirty: boolean;
};

export type FileFolderDeps = {
	siteId: number;
	path: string;
	listFiles?: (siteId: number, path: string) => Promise<FileListing>;
	uploadFiles?: (siteId: number, body: FormData) => Promise<void>;
	deleteFiles?: (siteId: number, query: string) => Promise<void>;
	getFileContent?: (siteId: number, path: string) => Promise<FileContent>;
	saveFileContent?: (siteId: number, path: string, content: string) => Promise<void>;
	onChange?: (state: FileFolderState) => void;
};

export function canEditFile(entry: FileEntry): boolean {
	return entry.type === 'file' && entry.size <= MAX_EDIT_BYTES;
}

/**
 * Headless controller for a single directory view in the site file browser.
 * Owns directory listing, sequential upload with overwrite confirmation,
 * two-step recursive delete escalation, and guarded text editing.
 */
export function createFileFolderController(deps: FileFolderDeps) {
	const { siteId, path } = deps;
	const list = deps.listFiles ?? ((id, p) => listFiles(id, p));
	const upload = deps.uploadFiles ?? ((id, body) => uploadFiles(id, body));
	const removeFiles = deps.deleteFiles ?? ((id, query) => deleteFiles(id, query));
	const readContent = deps.getFileContent ?? ((id, p) => getFileContent(id, p));
	const writeContent = deps.saveFileContent ?? ((id, p, c) => saveFileContent(id, p, c));

	let listRequest = 0;
	let editRequest = 0;
	let disposed = false;

	let listing: FileListing | null = null;
	let loading = false;
	let listError = '';
	let error = '';
	let notice = '';

	let uploading = false;
	let replace: File | null = null;
	let replaceError = '';

	let toDelete: FileEntry | null = null;
	let typed = '';
	let needTyped = false;
	let deleting = false;
	let deleteError = '';

	let editing: FileContent | null = null;
	let opening: FileEntry | null = null;
	let failedEdit: FileEntry | null = null;
	let text = '';
	let saving = false;
	let editError = '';
	let discardWarn = false;

	function getState(): FileFolderState {
		return {
			listing,
			loading,
			listError,
			error,
			notice,
			uploading,
			replace,
			replaceError,
			toDelete,
			typed,
			needTyped,
			deleting,
			deleteError,
			canConfirmDelete: toDelete !== null && (!needTyped || typed === toDelete.name),
			editing,
			opening,
			failedEdit,
			text,
			saving,
			editError,
			discardWarn,
			dirty: editing !== null && text !== editing.content
		};
	}

	function notify() {
		if (!disposed) deps.onChange?.(getState());
	}

	async function reload() {
		if (disposed) return;
		const request = ++listRequest;
		loading = true;
		listError = '';
		notify();
		try {
			const result = await list(siteId, path);
			if (!disposed && request === listRequest) listing = result;
		} catch (e) {
			if (!disposed && request === listRequest) listError = requestError(e);
		} finally {
			if (!disposed && request === listRequest) {
				loading = false;
				notify();
			}
		}
	}

	async function sendUpload(file: File, overwrite: boolean) {
		const fd = new FormData();
		fd.set('path', path);
		fd.set('overwrite', String(overwrite));
		fd.set('file', file, file.name);
		await upload(siteId, fd);
	}

	async function uploadAll(files: File[]) {
		if (disposed || files.length === 0) return;
		error = '';
		notice = '';
		uploading = true;
		notify();
		const failed: string[] = [];
		try {
			for (const f of files) {
				if (disposed) return;
				if (f.size > MAX_UPLOAD_BYTES) {
					failed.push(`${f.name}: larger than ${fmtSize(MAX_UPLOAD_BYTES)}`);
					continue;
				}
				try {
					await sendUpload(f, false);
				} catch (e) {
					if (disposed) return;
					if (e instanceof ApiError && e.code === 'exists') {
						replaceError = '';
						replace = f; // asks before replacing; later files wait for the next pick
						break;
					}
					failed.push(`${f.name}: ${requestError(e)}`);
				}
			}
		} finally {
			if (!disposed) {
				uploading = false;
			}
		}
		if (disposed) return;
		if (failed.length) error = failed.join('; ');
		notify();
		await reload();
	}

	async function confirmReplace() {
		if (disposed || !replace || uploading) return;
		uploading = true;
		replaceError = '';
		notify();
		try {
			await sendUpload(replace, true);
		} catch (e) {
			if (!disposed) replaceError = requestError(e);
			return;
		} finally {
			if (!disposed) {
				uploading = false;
				notify();
			}
		}
		if (disposed) return;
		replace = null;
		notify();
		await reload();
	}

	function cancelReplace() {
		replace = null;
		replaceError = '';
		notify();
	}

	function startDelete(entry: FileEntry) {
		toDelete = entry;
		typed = '';
		needTyped = false;
		deleteError = '';
		notify();
	}

	function setDeleteTyped(value: string) {
		typed = value;
		notify();
	}

	function cancelDelete() {
		toDelete = null;
		typed = '';
		needTyped = false;
		deleteError = '';
		notify();
	}

	async function confirmDelete() {
		if (disposed || !toDelete || deleting) return;
		if (needTyped && typed !== toDelete.name) return;
		deleting = true;
		deleteError = '';
		notify();
		try {
			const q = new URLSearchParams({ path: join(path, toDelete.name) });
			if (needTyped) q.set('recursive', 'true');
			await removeFiles(siteId, q.toString());
		} catch (e) {
			if (!disposed) {
				if (e instanceof ApiError && e.code === 'not_empty') needTyped = true;
				else deleteError = requestError(e);
			}
			return;
		} finally {
			if (!disposed) {
				deleting = false;
				notify();
			}
		}
		if (disposed) return;
		toDelete = null;
		typed = '';
		needTyped = false;
		notify();
		await reload();
	}

	async function edit(entry: FileEntry) {
		if (disposed) return;
		const request = ++editRequest;
		error = '';
		notice = '';
		failedEdit = null;
		opening = entry;
		notify();
		try {
			const res = await readContent(siteId, join(path, entry.name));
			if (disposed || request !== editRequest) return;
			text = res.content;
			editError = '';
			discardWarn = false;
			editing = res;
		} catch (err) {
			if (disposed || request !== editRequest) return;
			failedEdit = entry;
			error =
				err instanceof ApiError && err.code === 'binary'
					? `${entry.name} is not a text file and cannot be edited.`
					: requestError(err);
		} finally {
			if (!disposed && request === editRequest) {
				opening = null;
				notify();
			}
		}
	}

	function setText(value: string) {
		text = value;
		notify();
	}

	async function save() {
		if (disposed || !editing || saving) return;
		const file = editing;
		const content = text;
		saving = true;
		editError = '';
		notify();
		try {
			await writeContent(siteId, file.path, content);
		} catch (e) {
			if (!disposed) editError = requestError(e);
			return;
		} finally {
			if (!disposed) {
				saving = false;
				notify();
			}
		}
		if (disposed) return;
		editing = { ...file, content };
		discardWarn = false;
		notice = `Saved ${editing.path}`;
		notify();
		await reload();
	}

	// The first close with unsaved changes only warns; closing again discards them.
	function closeEditor() {
		if (saving) return;
		if (editing !== null && text !== editing.content && !discardWarn) {
			discardWarn = true;
			notify();
			return;
		}
		editing = null;
		discardWarn = false;
		editError = '';
		notify();
	}

	function dispose() {
		disposed = true;
		listRequest++;
		editRequest++;
	}

	return {
		getState,
		reload,
		uploadAll,
		confirmReplace,
		cancelReplace,
		startDelete,
		setDeleteTyped,
		cancelDelete,
		confirmDelete,
		edit,
		setText,
		save,
		closeEditor,
		dispose
	};
}
