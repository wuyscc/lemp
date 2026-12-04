import { redirect } from '@sveltejs/kit';
import { api, ApiError } from '#lib/api.js';

export const ssr = false;

export type User = { id: number; username: string; must_change: boolean; totp_enabled: boolean };

// Auth guard. Reading url.pathname makes this re-run on every navigation.
export async function load({ fetch, url }) {
	let user: User | null = null;
	try {
		user = await api<User>('GET', 'auth/me', undefined, fetch);
	} catch (e) {
		if (!(e instanceof ApiError && e.status === 401)) throw e;
	}
	const onLogin = url.pathname === '/login';
	if (!user && !onLogin) redirect(307, '/login');
	if (user && onLogin) redirect(307, '/');
	if (user?.must_change && url.pathname !== '/password') redirect(307, '/password');
	return { user };
}
