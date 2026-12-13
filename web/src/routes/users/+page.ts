import { pageRequest } from '#lib/page-request.js';
import type { PageLoadEvent } from './$types';
import { listUsers } from '#lib/api/users.js';

export const load = ({ fetch, depends }: PageLoadEvent) => {
	depends('app:users');
	return { request: pageRequest(listUsers(fetch).then((users) => ({ users }))) };
};
