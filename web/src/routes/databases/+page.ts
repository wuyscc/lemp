import { api, apiList } from '#lib/api.js';
import { PER_PAGE, type Database, type DBUser, type DbServer } from '#lib/databases.js';

export async function load({ fetch, url }) {
	const p = url.searchParams;
	const tab = p.get('tab') === 'users' ? 'users' : 'databases';
	const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: p.get('sort') ?? 'name' });
	if (p.get('q')) qs.set('q', p.get('q')!);
	const info = api<DbServer>('GET', 'db-server', undefined, fetch);
	if (tab === 'databases') {
		const [i, list] = await Promise.all([info, apiList<Database>(`databases?${qs}`, fetch)]);
		return { tab, info: i, databases: list.data, users: [] as DBUser[], options: [] as Database[], meta: list.meta };
	}
	// The grants editor lists every database (the API allows at most 100 per page).
	const [i, list, opts] = await Promise.all([
		info,
		apiList<DBUser>(`db-users?${qs}`, fetch),
		apiList<Database>('databases?per_page=100&sort=name', fetch)
	]);
	return { tab, info: i, databases: [] as Database[], users: list.data, options: opts.data, meta: list.meta };
}
