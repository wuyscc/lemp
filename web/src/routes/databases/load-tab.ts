import type { LayoutData } from './$types';
import { listDatabases, listDbUsers, PER_PAGE, type Database, type DBUser } from '#lib/api/databases.js';

export async function loadDatabaseTab(
	pendingRegistry: LayoutData['registry'], tab: 'databases' | 'users', p: URLSearchParams, fetch = globalThis.fetch
) {
	const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: p.get('sort') ?? 'name' });
	if (p.get('q')) qs.set('q', p.get('q')!);

	// Wait for entry/refresh sync before reading the registry. Search and sort reuse the layout data.
	const registry = await pendingRegistry;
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
