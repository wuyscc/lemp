import { z } from 'zod';
import { iniSchema } from './php.js';

// Mirrors internal/helper/validate.go and the siteReq tags in internal/server/sites.go.
const label = '[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?';
export const domainPat = `(?:${label}\\.)+[a-z](?:[a-z0-9-]{0,61}[a-z0-9])`;
const seg = '[A-Za-z0-9_-][A-Za-z0-9._-]{0,63}';
const domainRe = new RegExp(`^${domainPat}$`);
const rootRe = new RegExp(`^${seg}(?:/${seg}){0,7}$`);
const pathRe = /^\/[A-Za-z0-9._~/-]{0,254}$/;
const urlRe = new RegExp(`^https?://${domainPat}(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~/%?=&+-]{0,1000})?$`);
const authUserRe = /^[A-Za-z0-9._-]{1,32}$/;

export const MAX_DOMAIN = 57; // helper.MaxDomainLen: keeps the FPM socket path under the unix limit
export const MAX_REDIRECTS = 50;
export const MAX_CHILDREN = { min: 1, max: 200 };
export const PMS = ['static', 'dynamic', 'ondemand'] as const;

const validPath = (p: string) => pathRe.test(p) && !p.includes('//') && !`${p}/`.includes('/./') && !`${p}/`.includes('/../');
const bytes = (s: string) => new TextEncoder().encode(s).length;

export const domainSchema = z
	.string()
	.min(1, 'required')
	.max(MAX_DOMAIN, `must be at most ${MAX_DOMAIN} characters`)
	.refine((d) => domainRe.test(d), 'must be a lowercase domain such as example.com');

export const rootSchema = z
	.string()
	.refine((r) => r === '' || rootRe.test(r), 'use up to 8 folders of letters, digits, _ - . (no leading dot)');

export const redirectSchema = z.object({
	from: z.string().min(1, 'required').refine(validPath, 'must be a path like /old (letters, digits, . _ ~ / -)'),
	to: z
		.string()
		.min(1, 'required')
		.refine((t) => validPath(t) || urlRe.test(t), 'must be a path like /new or an http(s) URL with a lowercase host'),
	code: z.union([z.literal(301), z.literal(302)])
});
export type Redirect = z.infer<typeof redirectSchema>;

export const redirectsSchema = z
	.array(redirectSchema)
	.max(MAX_REDIRECTS, `at most ${MAX_REDIRECTS} redirects`)
	.superRefine((rs, ctx) => {
		const seen = new Set<string>();
		rs.forEach((r, i) => {
			if (seen.has(r.from)) ctx.addIssue({ code: 'custom', path: [i, 'from'], message: 'duplicate' });
			seen.add(r.from);
		});
	});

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
	hadAuth: boolean
) {
	if (!v.auth_enabled) return;
	if (!authUserRe.test(v.auth_user))
		ctx.addIssue({ code: 'custom', path: ['auth_user'], message: 'use 1-32 letters, digits, . _ -' });
	if (v.auth_password === '') {
		if (!hadAuth) ctx.addIssue({ code: 'custom', path: ['auth_password'], message: 'required' });
	} else if ([...v.auth_password].length < 8) {
		ctx.addIssue({ code: 'custom', path: ['auth_password'], message: 'must be at least 8 characters' });
	} else if (bytes(v.auth_password) > 72) {
		ctx.addIssue({ code: 'custom', path: ['auth_password'], message: 'must be at most 72 bytes' });
	}
}

export const createSiteSchema = z
	.object({
		domain: domainSchema,
		php_version: z.string(),
		root: rootSchema,
		redirects: redirectsSchema,
		...authFields
	})
	.superRefine((v, ctx) => checkAuth(v, ctx, false));

export const generalSchema = z.object({
	status: z.enum(['active', 'disabled']),
	root: rootSchema,
	ssl: z.boolean(),
	monitor: z.boolean(),
	monitor_path: z.string().refine((p) => p === '' || /^\/[A-Za-z0-9._~%/:@!$&'()*+,;=?-]{0,199}$/.test(p), 'must start with / and use URL path characters only')
});

export const poolSchema = z.object({
	php_version: z.string(),
	pm: z.enum(PMS),
	max_children: z
		.number('must be a number')
		.int('must be a whole number')
		.min(MAX_CHILDREN.min, `must be at least ${MAX_CHILDREN.min}`)
		.max(MAX_CHILDREN.max, `must be at most ${MAX_CHILDREN.max}`),
	ini: iniSchema
});

export const accessSchema = (hadAuth: boolean) =>
	z.object({ redirects: redirectsSchema, ...authFields }).superRefine((v, ctx) => checkAuth(v, ctx, hadAuth));
