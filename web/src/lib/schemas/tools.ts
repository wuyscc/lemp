import { z } from 'zod';
import type { SiteRules } from '#lib/api/rules.js';
import type { SettingKind, Tool } from '#lib/api/tools.js';

// Mirrors internal/helper/tools.go (checkTool, validPHPSetting) and meow's phpcfg_valid.
const adminUserRe = /^[A-Za-z0-9._@-]{1,60}$/;
const control = /[\u0000-\u001f\u007f]/;

const settingRe: Record<SettingKind, [RegExp, string]> = {
	size: [/^[0-9]{1,9}[KMG]$/, 'a size like 128M (K, M or G)'],
	int: [/^[0-9]{1,10}$/, 'a whole number'],
	onoff: [/^(On|Off)$/, 'On or Off'],
	timezone: [/^[A-Za-z_]+(\/[A-Za-z0-9_+-]+)*$/, 'a timezone like Europe/Berlin'],
	errlevel: [/^([0-9]{1,6}|E_[A-Z_]+( ?[&|^] ?~?E_[A-Z_]+)*)$/, 'a number or an expression like E_ALL & ~E_NOTICE']
};

export type ToolForm = {
	domain: string;
	php: string;
	db: boolean;
	user: string;
	db_name: string;
	db_user: string;
	admin: { enabled: boolean; user: string; email: string; password: string; title: string };
	settings: Record<string, string>;
};

export const emptyToolForm = (): ToolForm => ({
	domain: '',
	php: '',
	db: false,
	user: '',
	db_name: '',
	db_user: '',
	admin: { enabled: false, user: '', email: '', password: '', title: '' },
	settings: {}
});

/** Zod schema for the run dialog of one tool, generated from its argument list. */
export function toolFormSchema(tool: Tool, siteRules: SiteRules) {
	const domainRe = new RegExp(`^${siteRules.domain_pattern}$`);
	const emailRe = new RegExp(`^[A-Za-z0-9._%+-]{1,64}@${siteRules.domain_pattern}$`);
	const shape: Record<string, z.ZodType> = {};
	for (const a of tool.args) {
		switch (a.type) {
			case 'domain':
				shape.domain = z
					.string()
					.min(1, 'required')
					.max(siteRules.max_domain_len, `must be at most ${siteRules.max_domain_len} characters`)
					.refine((d) => domainRe.test(d), 'must be a lowercase domain such as example.com');
				break;
			case 'php':
				shape.php = z.string().refine((v) => v === '' || (a.options ?? []).includes(v), 'choose an installed version');
				break;
			case 'bool':
				shape[a.name] = z.boolean();
				break;
			case 'text':
				shape[a.name] = z.string().trim().max(32, 'at most 32 characters');
				break;
			case 'wp_admin':
				shape.admin = z
					.object({ enabled: z.boolean(), user: z.string(), email: z.string(), password: z.string(), title: z.string() })
					.superRefine((v, ctx) => {
						if (!v.enabled) return;
						const bad = (path: string, message: string) => ctx.addIssue({ code: 'custom', path: [path], message });
						if (!adminUserRe.test(v.user)) bad('user', '1-60 characters: letters, digits and . _ @ -');
						if (v.email && !emailRe.test(v.email)) bad('email', 'must be an email address with a lowercase domain');
						if (v.password && (v.password.length < 8 || v.password.length > 128 || control.test(v.password)))
							bad('password', 'use 8-128 characters, or leave empty to generate one');
						if (v.title.length > 100 || control.test(v.title)) bad('title', 'at most 100 characters');
					});
				break;
			case 'php_settings': {
				const kinds = new Map((a.fields ?? []).map((f) => [f.key, f.kind]));
				shape.settings = z.record(z.string(), z.string()).superRefine((v, ctx) => {
					const set = Object.entries(v).filter(([, val]) => val.trim() !== '');
					if (set.length === 0) ctx.addIssue({ code: 'custom', path: [], message: 'fill in at least one setting' });
					for (const [k, val] of set) {
						const [re, what] = settingRe[kinds.get(k) ?? 'int'];
						if (!re.test(val.trim())) ctx.addIssue({ code: 'custom', path: [k], message: `must be ${what}` });
					}
				});
				break;
			}
		}
	}
	return z.object(shape);
}

/** Request body for POST /tools/:tool/run: only the fields the tool takes, blanks left out. */
export function toolRunBody(tool: Tool, f: ToolForm): Record<string, unknown> {
	const body: Record<string, unknown> = {};
	for (const a of tool.args) {
		if (a.name === 'domain') body.domain = f.domain;
		else if (a.name === 'php') {
			if (f.php) body.php = f.php;
		} else if (a.name === 'db') {
			if (f.db) body.db = true;
		} else if (a.name === 'user') {
			if (f.user.trim()) body.user = f.user.trim();
		} else if (a.name === 'db_name' || a.name === 'db_user') {
			if ((tool.id === 'wp_install' || f.db) && f[a.name].trim()) body[a.name] = f[a.name].trim();
		} else if (a.name === 'admin') {
			if (f.admin.enabled) {
				const { enabled: _, ...rest } = f.admin;
				body.admin = Object.fromEntries(Object.entries(rest).filter(([k, v]) => k === 'user' || v !== ''));
			}
		} else if (a.name === 'settings') {
			body.settings = Object.fromEntries(Object.entries(f.settings).filter(([, v]) => v.trim() !== '').map(([k, v]) => [k, v.trim()]));
		}
	}
	return body;
}
