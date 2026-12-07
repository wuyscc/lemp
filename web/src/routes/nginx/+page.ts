import { orHelperError } from '#lib/api/client.js';
import { listNginxFiles, listSnippets, type NginxFile, type SnippetInfo } from '#lib/api/nginx.js';
import { listSites } from '#lib/api/sites.js';

export async function load({ fetch }) {
	const sites = await listSites('per_page=100&sort=domain', fetch);
	return orHelperError(
		async () => {
			const [files, catalogue] = await Promise.all([
				listNginxFiles(fetch),
				listSnippets(fetch)
			]);
			return { files, catalogue, sites: sites.data };
		},
		{ files: [] as NginxFile[], catalogue: [] as SnippetInfo[], sites: sites.data }
	);
}
