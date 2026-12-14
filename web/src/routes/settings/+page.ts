import { pageRequest } from '#lib/page-request.js';
import type { PageLoadEvent } from './$types';
import { getACMEEmail, getTimezone } from '#lib/api/system.js';

async function getPage({ fetch }: PageLoadEvent) {
	const [timezone, acmeEmail] = await Promise.all([
		getTimezone(fetch),
		getACMEEmail(fetch).catch(() => ({ email: '' }))
	]);
	return { timezone, acmeEmail };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
