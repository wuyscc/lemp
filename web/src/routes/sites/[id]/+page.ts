import { api } from '#lib/api/client.js';
import type { PhpInfo, Site } from '#lib/api/sites.js';

export async function load({ fetch, params }) {
	const [site, php] = await Promise.all([
		api<Site>('GET', `sites/${params.id}`, undefined, fetch),
		api<PhpInfo>('GET', 'php', undefined, fetch)
	]);
	return { site, php };
}
