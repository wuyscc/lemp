import { pageRequest } from '#lib/page-request.js';
import type { PageLoadEvent } from './$types';
import { listLogs } from '#lib/api/system.js';

async function getPage({ fetch }: PageLoadEvent) {
	return { logs: await listLogs(fetch) };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
