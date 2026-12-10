import { pageRequest } from '#lib/page-request.js';
import type { PageLoadEvent } from './$types';
import { orHelperError } from '#lib/api/client.js';
import { listSites } from '#lib/api/sites.js';
import { listToolJobs, listTools, type ToolJob } from '#lib/api/tools.js';

async function getPage({ fetch }: PageLoadEvent) {
	// The catalog is the panel's own; the job list lives in the helper.
	const [tools, sites, jobs] = await Promise.all([
		listTools(fetch),
		listSites('per_page=100&sort=domain', fetch),
		orHelperError(() => listToolJobs(fetch).then((jobs) => ({ jobs })), { jobs: [] as ToolJob[] })
	]);
	return { tools, sites: sites.data.map((s) => s.domain), jobs: jobs.jobs, error: jobs.error };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
