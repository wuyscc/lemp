import { pageRequest } from '#lib/request-state.svelte.js';
import type { PageLoadEvent } from './$types';
import { getPhpInfo } from '#lib/api/php.js';
import { getSite } from '#lib/api/sites.js';

async function getPage({ fetch, params }: PageLoadEvent) {
	const php = pageRequest(getPhpInfo(fetch));
	return { site: await getSite(params.id, fetch), php };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
