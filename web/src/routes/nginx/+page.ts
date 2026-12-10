import { pageRequest } from '#lib/page-request.js';
import type { PageLoadEvent } from './$types';
import { listNginxFiles, listSnippets } from '#lib/api/nginx.js';
import { loadSiteOptions } from '#lib/site-selection.svelte.js';

async function getPage({ fetch }: PageLoadEvent) {
	const [files, catalogue, sites] = await Promise.all([
		listNginxFiles(fetch), listSnippets(fetch), loadSiteOptions(fetch)
	]);
	return { files, catalogue, sites };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
