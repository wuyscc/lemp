import { pageRequest } from '#lib/page-request.js';
import type { PageLoadEvent } from './$types';
import { loadSelectedSite } from '#lib/site-selection.svelte.js';

export const load = ({ fetch, url }: PageLoadEvent) => ({
	request: pageRequest(loadSelectedSite(fetch, url.searchParams.get('site')))
});
