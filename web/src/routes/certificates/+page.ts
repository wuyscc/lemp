import { pageRequest } from '#lib/page-request.js';
import type { PageLoadEvent } from './$types';
import { listCerts, PER_PAGE } from '#lib/api/certs.js';
import { listSites } from '#lib/api/sites.js';

async function getPage({ fetch, url }: PageLoadEvent) {
	const p = url.searchParams;
	const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: p.get('sort') ?? 'not_after' });
	if (p.get('q')) qs.set('q', p.get('q')!);
	if (p.get('status')) qs.set('filter[status]', p.get('status')!);
	if (p.get('source')) qs.set('filter[source]', p.get('source')!);
	const [list, sites] = await Promise.all([
		listCerts(qs.toString(), fetch),
		// Only active sites have a vhost, which issuing and uploading require.
		listSites('per_page=100&sort=domain&filter[status]=active', fetch)
	]);
	return { certs: list.data, meta: list.meta, domains: sites.data.map((s) => s.domain) };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
