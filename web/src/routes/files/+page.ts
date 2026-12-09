import { pageRequest } from '#lib/page-request.js';
import type { PageLoadEvent } from './$types';
import { listSites } from '#lib/api/sites.js';

async function getPage({ fetch }: PageLoadEvent) {
	const sites = await listSites('per_page=100&sort=domain', fetch);
	return { sites: sites.data };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
