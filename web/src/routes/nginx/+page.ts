import { api, apiList, orHelperError } from '#lib/api.js';
import type { NginxFile, SnippetInfo } from '#lib/nginx.js';
import type { Site } from '#lib/sites.js';

export async function load({ fetch }) {
	const sites = await apiList<Site>('sites?per_page=100&sort=domain', fetch);
	return orHelperError(
		async () => {
			const [files, catalogue] = await Promise.all([
				api<NginxFile[]>('GET', 'nginx/files', undefined, fetch),
				api<SnippetInfo[]>('GET', 'nginx/snippets', undefined, fetch)
			]);
			return { files, catalogue, sites: sites.data };
		},
		{ files: [] as NginxFile[], catalogue: [] as SnippetInfo[], sites: sites.data }
	);
}
