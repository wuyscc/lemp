import { pageRequest } from '#lib/request-state.svelte.js';
import type { PageLoadEvent } from './$types';
import { listUsers } from '#lib/api/users.js';

export const load = ({ fetch, depends }: PageLoadEvent) => {
	depends('app:users');
	return { request: pageRequest(listUsers(fetch).then((users) => ({ users }))) };
};
