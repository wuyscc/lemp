import { pageRequest } from '#lib/request-state.svelte.js';
import type { PageLoadEvent } from './$types';
import { listCronEntries } from '#lib/api/cron.js';
import { loadSelectedSite } from '#lib/site-selection.svelte.js';

async function getPage({ fetch, url }: PageLoadEvent) {
	const { sites, site } = await loadSelectedSite(fetch, url.searchParams.get('site'));
	const entries = site ? await listCronEntries(site.id, fetch) : [];
	return { sites, site, entries };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)), selection: event.url.searchParams.get('site') ?? '' });
