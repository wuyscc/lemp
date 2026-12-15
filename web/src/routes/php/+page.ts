import { pageRequest } from '#lib/request-state.svelte.js';
import type { PageLoadEvent } from './$types';
import { orHelperError } from '#lib/api/client.js';
import { getPhpInfo } from '#lib/api/php.js';

const getPage = ({ fetch }: PageLoadEvent) =>
	orHelperError(() => getPhpInfo(fetch), { versions: [], ini_limits: {}, pool_limits: { pm: [], max_children: { min: 0, max: 0 } } });

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
