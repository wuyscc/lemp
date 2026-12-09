import { pageRequest } from '#lib/page-request.js';
import type { PageLoadEvent } from './$types';
import { listCerts, type Cert } from '#lib/api/certs.js';
import { listImportableSites, listSites, type Site } from '#lib/api/sites.js';
import { getEnv } from '#lib/api/system.js';

const PER_PAGE = 20;

function visibleCertificates(sites: Site[], fetcher: typeof fetch = fetch) {
	if (!sites.length) return Promise.resolve(new Map<string, Cert>());
	const query = new URLSearchParams({
		'filter[domain]': sites.map((s) => s.domain).join(','),
		per_page: String(sites.length)
	});
	return listCerts(query.toString(), fetcher)
		.then((list) => new Map(list.data.map((cert) => [cert.domain.toLowerCase(), cert])));
}

async function getPage({ fetch, url }: PageLoadEvent) {
	const p = url.searchParams;
	const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: p.get('sort') ?? 'domain' });
	if (p.get('q')) qs.set('q', p.get('q')!);
	if (p.get('status')) qs.set('filter[status]', p.get('status')!);
	const php = getEnv(fetch).then((env) => env.php).catch(() => null);
	const importable = listImportableSites(fetch).catch(() => null);
	const list = await listSites(qs.toString(), fetch);
	return { sites: list.data, meta: list.meta, php, importable, certificates: visibleCertificates(list.data, fetch).catch(() => null) };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
