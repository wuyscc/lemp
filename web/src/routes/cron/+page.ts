import { listCronEntries } from '#lib/api/cron.js';
import { listSites } from '#lib/api/sites.js';

export async function load({ fetch, url }) {
	const sites = (await listSites('per_page=100&sort=domain', fetch)).data;
	const id = Number(url.searchParams.get('site')) || sites[0]?.id || 0;
	const site = sites.find((s) => s.id === id) ?? null;
	const entries = site ? await listCronEntries(site.id, fetch) : [];
	return { sites, site, entries };
}
