import { pageRequest } from '#lib/request-state.svelte.js';
import type { PageLoadEvent } from './$types';
import { listCerts, type Cert } from '#lib/api/certs.js';
import { listImportableSites, listSites, type Site } from '#lib/api/sites.js';
import { getACMEEmail, getEnv } from '#lib/api/system.js';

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
	const environment = getEnv(fetch).catch(() => null);
	const acmeEmail = getACMEEmail(fetch).then((r) => r.email).catch(() => '');
	const php = environment.then((env) => env?.php ?? null);
	const databaseAvailable = environment.then((env) => !!env?.db.engine);
	const importable = listImportableSites(fetch).catch(() => null);
	let list = await listSites(qs.toString(), fetch);
	const lastPage = Math.max(1, list.meta.total_pages);
	if (list.meta.page > lastPage) {
		qs.set('page', String(lastPage));
		list = await listSites(qs.toString(), fetch);
	}
	return { sites: list.data, meta: list.meta, php, databaseAvailable, acmeEmail, importable, certificates: visibleCertificates(list.data, fetch).catch(() => null) };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
