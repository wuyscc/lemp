import { pageRequest } from '#lib/page-request.js';
import type { PageLoadEvent } from './$types';
import { listNginxFiles, listSnippets } from '#lib/api/nginx.js';
import { listSites } from '#lib/api/sites.js';

async function getPage({ fetch }: PageLoadEvent) {
	const [files, catalogue, sites] = await Promise.all([
		listNginxFiles(fetch), listSnippets(fetch), listSites('per_page=100&sort=domain', fetch)
	]);
	return { files, catalogue, sites: sites.data };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
