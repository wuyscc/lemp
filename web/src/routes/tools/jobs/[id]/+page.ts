import { api } from '#lib/api/client.js';
import type { Tool } from '#lib/api/tools.js';

// The job itself is polled in the page: reading it here would also hand out its one-time credentials.
export async function load({ fetch, params }) {
	return { id: params.id, tools: await api<Tool[]>('GET', 'tools', undefined, fetch) };
}
