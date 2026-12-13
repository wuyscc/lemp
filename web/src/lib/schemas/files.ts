import { z } from 'zod';

// Mirrors rpc.ValidFilePath and the file limits in internal/panel/helper/rpc (validate.go, protocol.go).
export const MAX_NAME = 200;
export const MAX_PATH = 1024;
export const MAX_DEPTH = 32;
export const MAX_EDIT_BYTES = 256 << 10;
export const MAX_UPLOAD_BYTES = 1 << 20;

// eslint-disable-next-line no-control-regex
const bad = /[\u0000-\u001f\u007f-\u009f\\]/;
const bytes = (s: string) => new TextEncoder().encode(s).length;

/** One file or folder name (no '/'). */
export const nameSchema = z
	.string()
	.min(1, 'required')
	.refine((n) => n !== '.' && n !== '..', 'cannot be . or ..')
	.refine((n) => !n.includes('/'), "cannot contain '/'")
	.refine((n) => !bad.test(n), 'cannot contain control characters or backslashes')
	.refine((n) => bytes(n) <= MAX_NAME, `must be at most ${MAX_NAME} bytes`);

export const newFolderSchema = z.object({ name: nameSchema });
export const renameSchema = z.object({ name: nameSchema });

/** True for "" (the site root) or a relative path of valid names. */
export function validPath(p: string): boolean {
	if (p === '') return true;
	if (bytes(p) > MAX_PATH) return false;
	const segs = p.split('/');
	return segs.length <= MAX_DEPTH && segs.every((s) => nameSchema.safeParse(s).success);
}
