import { apiList } from '#lib/api/client.js';
import type { Site } from '#lib/api/sites.js';

export async function load({ fetch }) {
	const sites = await apiList<Site>('sites?per_page=100&sort=domain', fetch);
	return { sites: sites.data };
}
