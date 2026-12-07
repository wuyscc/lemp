import { api, apiList } from '#lib/api/client.js';
import type { CronEntry } from '#lib/api/cron.js';
import type { Site } from '#lib/api/sites.js';

export async function load({ fetch, url }) {
	const sites = (await apiList<Site>('sites?per_page=100&sort=domain', fetch)).data;
	const id = Number(url.searchParams.get('site')) || sites[0]?.id || 0;
	const site = sites.find((s) => s.id === id) ?? null;
	const entries = site ? await api<CronEntry[]>('GET', `sites/${site.id}/cron`, undefined, fetch) : [];
	return { sites, site, entries };
}
