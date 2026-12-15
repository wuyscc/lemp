import { pageRequest } from '#lib/request-state.svelte.js';
import type { PageLoadEvent } from './$types';
import { orHelperError } from '#lib/api/client.js';
import { loadSiteOptions } from '#lib/site-selection.svelte.js';
import { listToolJobs, listTools, type ToolJob } from '#lib/api/tools.js';

async function getPage({ fetch }: PageLoadEvent) {
	// The catalog is the panel's own; the job list lives in the helper.
	const [tools, sites, jobs] = await Promise.all([
		listTools(fetch),
		loadSiteOptions(fetch),
		orHelperError(() => listToolJobs(fetch).then((jobs) => ({ jobs })), { jobs: [] as ToolJob[] })
	]);
	return { tools, sites, jobs: jobs.jobs, error: jobs.error };
}

export const load = (event: PageLoadEvent) => ({ request: pageRequest(getPage(event)) });
