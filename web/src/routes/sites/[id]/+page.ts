import { pageRequest } from '#lib/page-request.js';
import type { PageLoadEvent } from './$types';
import { getPhpInfo } from '#lib/api/php.js';
import { getSite } from '#lib/api/sites.js';

async function getPage({ fetch, params }: PageLoadEvent) {
	const php = getPhpInfo(fetch).catch(() => null);
	return { site: await getSite(params.id, fetch), php };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
