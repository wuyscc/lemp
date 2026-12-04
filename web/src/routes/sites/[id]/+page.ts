import { api } from '#lib/api.js';
import type { PhpInfo, Site } from '#lib/sites.js';

export async function load({ fetch, params }) {
	const [site, php] = await Promise.all([
		api<Site>('GET', `sites/${params.id}`, undefined, fetch),
		api<PhpInfo>('GET', 'php', undefined, fetch)
	]);
	return { site, php };
}
