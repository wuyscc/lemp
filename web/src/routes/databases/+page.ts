import {
	getDbLive,
	getDbServer,
	listDatabases,
	listDbUsers,
	PER_PAGE,
	type Database,
	type DBUser
} from '#lib/api/databases.js';

export async function load({ fetch, url }) {
	const p = url.searchParams;
	const tab = p.get('tab') === 'users' ? 'users' : 'databases';
	const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: p.get('sort') ?? 'name' });
	if (p.get('q')) qs.set('q', p.get('q')!);
	const info = getDbServer(fetch);
	// Objects on the server that the panel does not manage; the lists still work without it.
	const live = getDbLive(fetch).catch(() => null);
	if (tab === 'databases') {
		const [i, list, lv] = await Promise.all([info, listDatabases(qs.toString(), fetch), live]);
		return { tab, info: i, live: lv, databases: list.data, users: [] as DBUser[], options: [] as Database[], meta: list.meta };
	}
	// The grants editor lists every database (the API allows at most 100 per page).
	const [i, list, opts, lv] = await Promise.all([
		info,
		listDbUsers(qs.toString(), fetch),
		listDatabases('per_page=100&sort=name', fetch),
		live
	]);
	return { tab, info: i, live: lv, databases: [] as Database[], users: list.data, options: opts.data, meta: list.meta };
}
