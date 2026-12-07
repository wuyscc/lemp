import { api, apiList } from '#lib/api/client.js';
import type { ImportableSite, Site } from '#lib/api/sites.js';

const PER_PAGE = 20;

export async function load({ fetch, url }) {
	const p = url.searchParams;
	const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: p.get('sort') ?? 'domain' });
	if (p.get('q')) qs.set('q', p.get('q')!);
	if (p.get('status')) qs.set('filter[status]', p.get('status')!);
	const [list, env, importable] = await Promise.all([
		apiList<Site>(`sites?${qs}`, fetch),
		api<{ php: string[] }>('GET', 'system/env', undefined, fetch),
		// Optional: without the helper the page still lists the panel's own sites.
		api<ImportableSite[]>('GET', 'sites/importable', undefined, fetch).catch(() => [] as ImportableSite[])
	]);
	return { sites: list.data, meta: list.meta, php: env.php, importable };
}
