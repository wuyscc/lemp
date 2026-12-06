import { z } from 'zod';

// Mirrors helper.validNginxName and the content cap in internal/helper (nginxfile.go, MaxContentBytes).
export const MAX_NGINX_BYTES = 1 << 20;
const nginxNameRe = /^(snippets\/)?[A-Za-z0-9][A-Za-z0-9._-]{0,200}\.conf$/;

export const nginxNameSchema = z
	.string()
	.min(1, 'required')
	.regex(nginxNameRe, 'use NAME.conf or snippets/NAME.conf (letters, digits, . _ -)')
	.refine((n) => n !== '00-lemp.conf', 'this file is managed by the panel and cannot be edited');

export const nginxContentSchema = z
	.string()
	.refine((c) => new TextEncoder().encode(c).length <= MAX_NGINX_BYTES, 'must be at most 1 MiB');

export const newNginxFileSchema = z.object({ name: nginxNameSchema });

/** A catalogue variable as served by GET /nginx/snippets (internal/core/stack/nginx/snippets/vars.go). */
export type SnippetVar = {
	name: string;
	label: string;
	help?: string;
	kind: 'int' | 'bool' | 'enum' | 'size' | 'duration' | 'path' | 'upstream' | 'origin';
	default: string;
	options?: string[];
	min?: number;
	max?: number;
	required?: boolean;
};

const MAX_VALUE = 200;
// eslint-disable-next-line no-control-regex
const unsafe = /[\u0000-\u0020\u007f-\uffff;{}"'\\$`#]/;
const size = /^[1-9][0-9]{0,5}[km]?$/;
const duration = /^[1-9][0-9]{0,4}(s|m|h|d|w|M|y)$/;
const path = /^\/([A-Za-z0-9._-]+\/)+$/;
const label = /^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$/;

function hostOk(h: string): boolean {
	if (h.startsWith('[') && h.endsWith(']')) return h.includes(':') && /^[0-9A-Fa-f:.]+$/.test(h.slice(1, -1));
	return h.length <= 253 && h.split('.').every((l) => label.test(l));
}

/** scheme://host[:port], no path, query or userinfo. */
function originOk(o: string): boolean {
	const m = /^https?:\/\/(\[[^\]]*\]|[^:/]*)(?::([0-9]+))?$/.exec(o);
	if (!m) return false;
	if (m[2] !== undefined && (String(Number(m[2])) !== m[2] || Number(m[2]) < 1 || Number(m[2]) > 65535)) return false;
	return hostOk(m[1]);
}

/** One variable's value; the message is what the helper would answer, caught before the request. */
export function snippetVarSchema(v: SnippetVar) {
	return z.string().superRefine((val, ctx) => {
		const bad = (message: string) => ctx.addIssue({ code: 'custom', message });
		if (val === '' && !v.required) return; // empty = use the default
		if (val === '') return bad('required');
		if (v.kind !== 'enum') {
			if (val.length > MAX_VALUE) return bad(`at most ${MAX_VALUE} characters`);
			if (unsafe.test(val)) return bad('contains a character that is not allowed');
		}
		switch (v.kind) {
			case 'int': {
				const n = Number(val);
				if (!/^-?[0-9]+$/.test(val) || n < (v.min ?? 0) || n > (v.max ?? 0))
					bad(`must be a whole number from ${v.min ?? 0} to ${v.max ?? 0}`);
				break;
			}
			case 'bool':
				if (val !== 'true' && val !== 'false') bad('must be true or false');
				break;
			case 'enum':
				if (!(v.options ?? []).includes(val)) bad(`must be one of ${(v.options ?? []).join(', ')}`);
				break;
			case 'size':
				if (!size.test(val)) bad('must be a size like 512, 64k or 10m');
				break;
			case 'duration':
				if (!duration.test(val)) bad('must be a time like 30s, 10m, 12h or 30d');
				break;
			case 'path':
				if (!path.test(val) || val.includes('/./') || val.includes('/../'))
					bad('must be a path like /api/ (plain segments, trailing slash, not /)');
				break;
			case 'upstream':
				if (!originOk(val)) bad('must be http://host[:port] or https://host[:port] with no path');
				break;
			case 'origin':
				if (val !== '*' && !originOk(val)) bad('must be * or http(s)://host[:port]');
				break;
		}
	});
}

/** Checks every variable; returns the messages by variable name (empty = valid). */
export function checkSnippetVars(vars: SnippetVar[], values: Record<string, string>): Record<string, string> {
	const errs: Record<string, string> = {};
	for (const v of vars) {
		const r = snippetVarSchema(v).safeParse(values[v.name] ?? '');
		if (!r.success) errs[v.name] = r.error.issues[0].message;
	}
	return errs;
}
