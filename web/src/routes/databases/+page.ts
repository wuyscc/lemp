import { pageRequest } from '#lib/page-request.js';
import type { PageLoadEvent } from './$types';
import { listDatabases, listDbUsers, PER_PAGE, type Database, type DBUser } from '#lib/api/databases.js';

async function getPage({ fetch, url, parent }: PageLoadEvent) {
	const p = url.searchParams;
	const tab = p.get('tab') === 'users' ? 'users' : 'databases';
	const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: p.get('sort') ?? 'name' });
	if (p.get('q')) qs.set('q', p.get('q')!);

	// Wait for entry/refresh sync before reading the registry. Search and sort reuse the layout data.
	const registry = await (await parent()).registry;
	if (registry.value === null) throw registry.cause;
	const { info } = registry.value;
	const empty = {
		...registry.value, tab, databases: [] as Database[], users: [] as DBUser[], options: [] as Database[],
		meta: { page: 1, per_page: PER_PAGE, total: 0, total_pages: 0 }
	};
	if (!info.engine) return empty;
	if (tab === 'databases') {
		const list = await listDatabases(qs.toString(), fetch);
		return { ...empty, databases: list.data, meta: list.meta };
	}
	const [list, opts] = await Promise.all([
		listDbUsers(qs.toString(), fetch),
		listDatabases('per_page=100&sort=name', fetch)
	]);
	return { ...empty, users: list.data, options: opts.data, meta: list.meta };
}

export const load = (event: PageLoadEvent) => ({
	tab: event.url.searchParams.get('tab') === 'users' ? 'users' : 'databases',
	request: pageRequest(getPage(event))
});
