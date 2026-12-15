import { pageRequest } from '#lib/request-state.svelte.js';
import type { PageLoadEvent } from './$types';
import { orHelperError } from '#lib/api/client.js';
import { listServices, type Service } from '#lib/api/system.js';

const getPage = ({ fetch }: PageLoadEvent) =>
	orHelperError(async () => ({ services: await listServices(fetch) }), { services: [] as Service[] });

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
