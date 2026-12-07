import { listSites } from '#lib/api/sites.js';

export async function load({ fetch }) {
	const sites = await listSites('per_page=100&sort=domain', fetch);
	return { sites: sites.data };
}
