import { listTools } from '#lib/api/tools.js';

// The job itself is polled in the page: reading it here would also hand out its one-time credentials.
export function load({ fetch, params }) {
	return { id: params.id, tools: listTools(fetch).catch(() => []) };
}
