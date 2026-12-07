import { apiList, orHelperError } from '#lib/api/client.js';
import { PER_PAGE, type Cert } from '#lib/api/certs.js';
import type { Site } from '#lib/api/sites.js';

export async function load({ fetch, url }) {
	const p = url.searchParams;
	const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: p.get('sort') ?? 'not_after' });
	if (p.get('q')) qs.set('q', p.get('q')!);
	if (p.get('status')) qs.set('filter[status]', p.get('status')!);
	if (p.get('source')) qs.set('filter[source]', p.get('source')!);
	const empty = { certs: [] as Cert[], meta: { page: 1, per_page: PER_PAGE, total: 0, total_pages: 0 }, domains: [] as string[] };
	return orHelperError(async () => {
		const [list, sites] = await Promise.all([
			apiList<Cert>(`certificates?${qs}`, fetch),
			// Only active sites have a vhost, which issuing and uploading require.
			apiList<Site>('sites?per_page=100&sort=domain&filter[status]=active', fetch)
		]);
		return { certs: list.data, meta: list.meta, domains: sites.data.map((s) => s.domain) };
	}, empty);
}
