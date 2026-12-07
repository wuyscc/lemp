import { redirect } from '@sveltejs/kit';
import { me, type User } from '#lib/api/auth.js';
import { ApiError } from '#lib/api/client.js';
import { getRules, type SystemRules } from '#lib/api/rules.js';

export const ssr = false;

export type { User };

let cachedRules: SystemRules | null = null;

// Auth guard. Reading url.pathname makes this re-run on every navigation.
export async function load({ fetch, url }) {
	let user: User | null = null;
	try {
		user = await me(fetch);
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
			rules = cachedRules ??= await getRules(fetch);
		} catch (e) {
			if (!(e instanceof ApiError && e.status === 403 && e.code === 'password_change_required')) throw e;
		}
	}
	return { user, rules };
}
