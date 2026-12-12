import { pageRequest } from '#lib/page-request.js';
import type { PageLoadEvent } from './$types';
import { getTimezone } from '#lib/api/system.js';

async function getPage({ fetch }: PageLoadEvent) {
	return { timezone: await getTimezone(fetch) };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
