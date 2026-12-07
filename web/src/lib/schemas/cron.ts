import { z } from 'zod';
import type { CronRules } from '#lib/api/rules.js';

function num(s: string, lo: number, hi: number): number | null {
	if (!/^[0-9]{1,2}$/.test(s)) return null;
	const n = Number(s);
	return n >= lo && n <= hi ? n : null;
}

function validField(f: string, lo: number, hi: number, fieldRe: RegExp): boolean {
	if (!fieldRe.test(f)) return false;
	return f.split(',').every((part) => {
		const [base, step, ...extra] = part.split('/');
		if (extra.length > 0) return false;
		if (step !== undefined && num(step, 1, hi) === null) return false;
		if (base === '*') return true;
		const [a, b, ...more] = base.split('-');
		if (more.length > 0) return false;
		const x = num(a, lo, hi);
		if (x === null) return false;
		if (b !== undefined) {
			const y = num(b, lo, hi);
			return y !== null && y >= x;
		}
		return step === undefined; // "5/10" is not portable
	});
}

export function validSchedule(s: string, r: CronRules): boolean {
	if (r.specials.includes(s)) return true;
	const fieldRe = new RegExp(r.field_pattern);
	const f = s.split(' ');
	return f.length === r.ranges.length && f.every((x, i) => validField(x, r.ranges[i][0], r.ranges[i][1], fieldRe));
}

export const validScript = (p: string, r: CronRules) => new RegExp(r.script_pattern).test(p);

export function cronSchema(r: CronRules) {
	const scriptRe = new RegExp(r.script_pattern);
	return z
		.object({
			schedule: z
				.string()
				.refine((s) => validSchedule(s, r), 'must be five numeric cron fields or @hourly, @daily, @weekly, @monthly, @yearly'),
			kind: z.enum(['php', 'artisan']),
			script: z.string(),
			enabled: z.boolean()
		})
		.superRefine((v, ctx) => {
			if (v.kind === 'php' && !scriptRe.test(v.script))
				ctx.addIssue({ code: 'custom', path: ['script'], message: 'must be a .php path inside the site, like scripts/job.php' });
			if (v.kind === 'artisan' && v.script !== '')
				ctx.addIssue({ code: 'custom', path: ['script'], message: 'must be empty for Laravel schedule:run' });
		});
}
