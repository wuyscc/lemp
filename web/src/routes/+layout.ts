import { redirect } from '@sveltejs/kit';
import { api, ApiError } from '#lib/api/client.js';
import type { SystemRules } from '#lib/api/rules.js';

export const ssr = false;

export type User = { id: number; username: string; must_change: boolean; totp_enabled: boolean };

let cachedRules: SystemRules | null = null;

// Auth guard. Reading url.pathname makes this re-run on every navigation.
export async function load({ fetch, url }) {
	let user: User | null = null;
	try {
		user = await api<User>('GET', 'auth/me', undefined, fetch);
	} catch (e) {
		if (!(e instanceof ApiError && e.status === 401)) throw e;
	}
	if (!user) cachedRules = null;
	const onLogin = url.pathname === '/login';
	if (!user && !onLogin) redirect(307, '/login');
	if (user && onLogin) redirect(307, '/');
	if (user?.must_change && url.pathname !== '/password') redirect(307, '/password');
	let rules: SystemRules | null = null;
	if (user && !user.must_change) {
		try {
			rules = cachedRules ??= await api<SystemRules>('GET', 'system/rules', undefined, fetch);
		} catch (e) {
			if (!(e instanceof ApiError && e.status === 403 && e.code === 'password_change_required')) throw e;
		}
	}
	return { user, rules };
}
