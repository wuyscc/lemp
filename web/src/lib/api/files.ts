import { api } from './client.js';

export type FileEntry = {
	name: string;
	type: 'file' | 'dir' | 'symlink' | 'other';
	size: number;
	mode: string;
	modified: string;
};

export type FileListing = { path: string; entries: FileEntry[]; truncated: boolean };
export type FileContent = { path: string; content: string; size: number; mode: string; modified: string };

export const join = (dir: string, name: string) => (dir ? `${dir}/${name}` : name);

export function crumbs(path: string): { name: string; path: string }[] {
	const out: { name: string; path: string }[] = [];
	let acc = '';
	for (const seg of path.split('/').filter(Boolean)) {
		acc = join(acc, seg);
		out.push({ name: seg, path: acc });
	}
	return out;
}

export function fmtSize(n: number): string {
	if (n < 1024) return `${n} B`;
	const u = ['KiB', 'MiB', 'GiB'];
	let v = n / 1024;
	let i = 0;
	while (v >= 1024 && i < u.length - 1) {
		v /= 1024;
		i++;
	}
	return `${v < 10 ? v.toFixed(1) : Math.round(v)} ${u[i]}`;
}

export const fmtDate = (iso: string) => iso.slice(0, 16).replace('T', ' ');

export const listFiles = (siteId: number, path: string, f: typeof fetch = fetch) =>
	api<FileListing>('GET', `sites/${siteId}/files?path=${encodeURIComponent(path)}`, undefined, f);
export const uploadFiles = (siteId: number, body: FormData, f: typeof fetch = fetch) =>
	api<void>('POST', `sites/${siteId}/files/upload`, body, f);
export const createDir = (siteId: number, path: string, f: typeof fetch = fetch) =>
	api<void>('POST', `sites/${siteId}/files/dir`, { path }, f);
export const renameFile = (siteId: number, from: string, to: string, f: typeof fetch = fetch) =>
	api<void>('POST', `sites/${siteId}/files/rename`, { from, to }, f);
export const deleteFiles = (siteId: number, query: string, f: typeof fetch = fetch) =>
	api<void>('DELETE', `sites/${siteId}/files?${query}`, undefined, f);
export const getFileContent = (siteId: number, path: string, f: typeof fetch = fetch) =>
	api<FileContent>('GET', `sites/${siteId}/files/content?path=${encodeURIComponent(path)}`, undefined, f);
export const saveFileContent = (siteId: number, path: string, content: string, f: typeof fetch = fetch) =>
	api<void>('PUT', `sites/${siteId}/files/content`, { path, content }, f);
