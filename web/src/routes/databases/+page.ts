import { ApiError } from '#lib/api/client.js';
import {
	getDbLive,
	getDbServer,
	listDatabases,
	listDbUsers,
	PER_PAGE,
	syncDbRegistry,
	type Database,
	type DbLive,
	type DBUser
} from '#lib/api/databases.js';

export async function load({ fetch, url }) {
	const p = url.searchParams;
	const tab = p.get('tab') === 'users' ? 'users' : 'databases';
	const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: p.get('sort') ?? 'name' });
	if (p.get('q')) qs.set('q', p.get('q')!);
	const info = await getDbServer(fetch);
	let syncError: string | null = null;
	let live: DbLive | null | Promise<DbLive | null> = null;
	if (info.engine) {
		try {
			live = await syncDbRegistry(fetch);
		} catch (err) {
			syncError = err instanceof Error && err.message ? err.message : 'An unexpected error occurred.';
			// A registry write error can still leave live discovery available.
			if (err instanceof ApiError && err.status === 500) {
				live = getDbLive(fetch).catch(() => null);
			}
		}
	}
	if (tab === 'databases') {
		const [list, lv] = await Promise.all([listDatabases(qs.toString(), fetch), live]);
		return { tab, info, syncError, live: lv, databases: list.data, users: [] as DBUser[], options: [] as Database[], meta: list.meta };
	}
	// The grants editor lists every database (the API allows at most 100 per page).
	const [list, opts, lv] = await Promise.all([
		listDbUsers(qs.toString(), fetch),
		listDatabases('per_page=100&sort=name', fetch),
		live
	]);
	return { tab, info, syncError, live: lv, databases: [] as Database[], users: list.data, options: opts.data, meta: list.meta };
}
