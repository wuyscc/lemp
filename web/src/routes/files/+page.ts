import { apiList } from '#lib/api.js';
import type { Site } from '#lib/sites.js';

export async function load({ fetch }) {
	const sites = await apiList<Site>('sites?per_page=100&sort=domain', fetch);
	return { sites: sites.data };
}
