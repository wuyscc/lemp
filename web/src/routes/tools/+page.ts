import { api, apiList, orHelperError } from '#lib/api/client.js';
import type { Site } from '#lib/api/sites.js';
import type { Tool, ToolJob } from '#lib/api/tools.js';

export async function load({ fetch }) {
	// The catalog is the panel's own; the job list lives in the helper.
	const [tools, sites, jobs] = await Promise.all([
		api<Tool[]>('GET', 'tools', undefined, fetch),
		apiList<Site>('sites?per_page=100&sort=domain', fetch),
		orHelperError(() => api<ToolJob[]>('GET', 'tools/jobs', undefined, fetch).then((jobs) => ({ jobs })), { jobs: [] as ToolJob[] })
	]);
	return { tools, sites: sites.data.map((s) => s.domain), jobs: jobs.jobs, error: jobs.error };
}
