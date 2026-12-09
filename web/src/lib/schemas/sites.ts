import { z } from 'zod';
import type { PHPRules, SiteRules } from '#lib/api/rules.js';
import type { Redirect, Site } from '#lib/api/sites.js';
import { ApiError } from '#lib/api/client.js';
import { applyApiError, requestError, type SuperForm } from '#lib/errors.js';
import { iniSchema } from './php.js';

export type { Redirect };

const validPath = (pathRe: RegExp, p: string) =>
	pathRe.test(p) && !p.includes('//') && !`${p}/`.includes('/./') && !`${p}/`.includes('/../');
const bytes = (s: string) => new TextEncoder().encode(s).length;

export function domainSchema(r: SiteRules) {
	const domainRe = new RegExp(`^${r.domain_pattern}$`);
	return z
		.string()
		.min(1, 'required')
		.max(r.max_domain_len, `must be at most ${r.max_domain_len} characters`)
		.refine((d) => domainRe.test(d), 'must be a lowercase domain such as example.com');
}

export function rootSchema(r: SiteRules) {
	const rootRe = new RegExp(r.root_pattern);
	return z
		.string()
		.refine((v) => v === '' || rootRe.test(v), 'use up to 8 folders of letters, digits, _ - . (no leading dot)');
}

export function redirectSchema(r: SiteRules) {
	const pathRe = new RegExp(r.url_path_pattern);
	const urlRe = new RegExp(r.url_pattern);
	return z.object({
		from: z.string().min(1, 'required').refine((p) => validPath(pathRe, p), 'must be a path like /old (letters, digits, . _ ~ / -)'),
		to: z
			.string()
			.min(1, 'required')
			.refine((t) => validPath(pathRe, t) || urlRe.test(t), 'must be a path like /new or an http(s) URL with a lowercase host'),
		code: z.union([z.literal(301), z.literal(302)])
	});
}

export function redirectsSchema(r: SiteRules) {
	return z
		.array(redirectSchema(r))
		.max(r.max_redirects, `at most ${r.max_redirects} redirects`)
		.superRefine((rs, ctx) => {
			const seen = new Set<string>();
			rs.forEach((item, i) => {
				if (seen.has(item.from)) ctx.addIssue({ code: 'custom', path: [i, 'from'], message: 'duplicate' });
				seen.add(item.from);
			});
		});
}

// Basic auth as flat form fields; mapped to basic_auth{user,password} on submit.
// A blank password is allowed only when the site already has one stored (hadAuth).
const authFields = {
	auth_enabled: z.boolean(),
	auth_user: z.string(),
	auth_password: z.string()
};

export function checkAuth(
	v: { auth_enabled: boolean; auth_user: string; auth_password: string },
	ctx: z.RefinementCtx,
	hadAuth: boolean,
	r: SiteRules
) {
	if (!v.auth_enabled) return;
	const authUserRe = new RegExp(r.auth_user_pattern);
	if (!authUserRe.test(v.auth_user))
		ctx.addIssue({ code: 'custom', path: ['auth_user'], message: 'use 1-32 letters, digits, . _ -' });
	if (v.auth_password === '') {
		if (!hadAuth) ctx.addIssue({ code: 'custom', path: ['auth_password'], message: 'required' });
	} else if ([...v.auth_password].length < r.auth_password.min) {
		ctx.addIssue({ code: 'custom', path: ['auth_password'], message: `must be at least ${r.auth_password.min} characters` });
	} else if (bytes(v.auth_password) > r.auth_password.max) {
		ctx.addIssue({ code: 'custom', path: ['auth_password'], message: `must be at most ${r.auth_password.max} bytes` });
	}
}

export function suggestedUser(domain: string): string {
	const d = domain.trim().toLowerCase();
	if (!d) return 's_example_com';
	return 's_' + d.replace(/[^a-z0-9]/g, '_');
}

export function acmeEmailSchema(r: SiteRules) {
	const email = new RegExp(`^[A-Za-z0-9._%+-]{1,64}@${r.domain_pattern}$`);
	return z.string().max(254).refine((value) => email.test(value), 'Enter an email address with a lowercase domain.');
}

export function createSiteSchema(r: SiteRules) {
	return z
		.object({
			domain: domainSchema(r),
			user: z
				.string()
				.refine((v) => v === '' || /^[a-z][a-z0-9_-]{2,31}$/.test(v), 'use 3-32 lowercase letters, digits, _ or - (start with a letter)'),
			php_version: z.string(),
			root: rootSchema(r),
			enable_https: z.boolean(),
			https_email: z.string(),
			redirects: redirectsSchema(r),
			...authFields
		})
		.superRefine((v, ctx) => {
			checkAuth(v, ctx, false, r);
			if (v.enable_https && !acmeEmailSchema(r).safeParse(v.https_email.trim()).success) {
				ctx.addIssue({ code: 'custom', path: ['https_email'], message: 'Enter an email address with a lowercase domain.' });
			}
		});
}

export function generalSchema(r: SiteRules) {
	const monitorRe = new RegExp(r.monitor_path_pattern);
	return z.object({
		status: z.enum(['active', 'disabled']),
		root: rootSchema(r),
		monitor: z.boolean(),
		monitor_path: z
			.string()
			.refine((p) => p === '' || monitorRe.test(p), 'must start with / and use URL path characters only')
	});
}

export function poolSchema(r: PHPRules) {
	return z.object({
		php_version: z.string(),
		pm: z.string().refine((v) => r.pms.includes(v), 'invalid process manager'),
		max_children: z
			.number('must be a number')
			.int('must be a whole number')
			.min(r.children.min, `must be at least ${r.children.min}`)
			.max(r.children.max, `must be at most ${r.children.max}`),
		ini: iniSchema(r.ini_limits)
	});
}

export function accessSchema(r: SiteRules, hadAuth: boolean) {
	return z.object({ redirects: redirectsSchema(r), ...authFields }).superRefine((v, ctx) => checkAuth(v, ctx, hadAuth, r));
}

/** PUT /sites/:id replaces the whole site, so every tab sends the stored values plus its own changes. */
export function siteBody(s: Site, patch: Record<string, unknown>) {
	return {
		domain: s.domain,
		status: s.status,
		php_version: s.php_version,
		root: s.root,
		redirects: s.redirects,
		monitor: s.monitor,
		monitor_path: s.monitor_path,
		basic_auth: s.basic_auth ? { user: s.basic_auth.user, password: '' } : null,
		pool: s.pool,
		ini: s.ini,
		...patch
	};
}

/** API basic_auth value from the flat form fields. */
export const authBody = (v: { auth_enabled: boolean; auth_user: string; auth_password: string }) =>
	v.auth_enabled ? { user: v.auth_user, password: v.auth_password } : null;

export const SITE_FIELD_RENAMES: Record<string, string> = {
	'basic_auth.user': 'auth_user',
	'basic_auth.password': 'auth_password',
	'pool.pm': 'pm',
	'pool.max_children': 'max_children',
	'lets_encrypt.email': 'https_email'
};

const PHP_TAB_FIELDS = ['php_version', 'pm', 'max_children', 'ini'];

/**
 * Maps site API field errors onto a site form using `SITE_FIELD_RENAMES`. Errors for fields the
 * form does not show are listed in the returned message, since every save sends the whole site.
 */
export function siteFormError(form: SuperForm, e: unknown): string {
	const msg = applyApiError(form, e, SITE_FIELD_RENAMES);
	if (!msg || !(e instanceof ApiError)) return msg;
	const root = (field: string) => (SITE_FIELD_RENAMES[field] ?? field).split(/[.[]/)[0];
	const hidden = e.fields.filter((f) => !(root(f.field) in form.data));
	const detail = requestError(new ApiError(e.status, e.code, e.message, hidden), true);
	return hidden.some((f) => PHP_TAB_FIELDS.includes(root(f.field))) ? `${detail}. Fix it on the PHP tab.` : detail;
}
