import { listCerts, type Cert } from '#lib/api/certs.js';
import { listImportableSites, listSites, type ImportableSite } from '#lib/api/sites.js';
import { getEnv } from '#lib/api/system.js';

const PER_PAGE = 20;

export async function load({ fetch, url }) {
	const p = url.searchParams;
	const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: p.get('sort') ?? 'domain' });
	if (p.get('q')) qs.set('q', p.get('q')!);
	if (p.get('status')) qs.set('filter[status]', p.get('status')!);
	const [list, env, importable, certs] = await Promise.all([
		listSites(qs.toString(), fetch),
		getEnv(fetch),
		// Optional: without the helper the page still lists the panel's own sites.
		listImportableSites(fetch).catch(() => [] as ImportableSite[]),
		listCerts('per_page=100', fetch).catch(() => null)
	]);
	const certsByDomain: Record<string, Cert> = {};
	for (const c of certs?.data ?? []) {
		certsByDomain[c.domain] = c;
	}
	return { sites: list.data, meta: list.meta, php: env.php, importable, certsByDomain };
}
