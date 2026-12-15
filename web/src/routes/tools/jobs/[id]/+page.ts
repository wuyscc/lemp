import { listTools } from '#lib/api/tools.js';
import { jobConsoleReference } from '#lib/job-console.js';

// The job itself is polled in the page: reading it here would also hand out its one-time credentials.
export function load({ fetch, params, url }) {
	const reference = jobConsoleReference(params.id, url.searchParams.get('source'));
	const tools = reference.adapter === 'clamav' ? Promise.resolve([]) : listTools(fetch).catch(() => []);
	return { reference, tools };
}
