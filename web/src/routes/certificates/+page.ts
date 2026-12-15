import { pageRequest } from '#lib/request-state.svelte.js';
import type { PageLoadEvent } from './$types';
import { listCerts, PER_PAGE } from '#lib/api/certs.js';
import { getACMEEmail } from '#lib/api/system.js';
import { loadSiteOptions } from '#lib/site-selection.svelte.js';

async function getPage({ fetch, url }: PageLoadEvent) {
	const p = url.searchParams;
	const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: p.get('sort') ?? 'not_after' });
	if (p.get('q')) qs.set('q', p.get('q')!);
	if (p.get('status')) qs.set('filter[status]', p.get('status')!);
	if (p.get('source')) qs.set('filter[source]', p.get('source')!);
	const [list, sites, acmeEmail] = await Promise.all([
		listCerts(qs.toString(), fetch),
		// Only active sites have a vhost, which issuing and uploading require.
		loadSiteOptions(fetch, true),
		getACMEEmail(fetch).then((r) => r.email).catch(() => '')
	]);
	return { certs: list.data, meta: list.meta, sites, acmeEmail };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
