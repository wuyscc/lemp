import { z } from 'zod';

// Mirrors helper.ValidCronSchedule / ValidCronScript and cronReq in internal/server/cron.go.
export const MAX_CRON_ENTRIES = 20;
export const SPECIALS = ['@hourly', '@daily', '@weekly', '@monthly', '@yearly'] as const;
const RANGES: [number, number][] = [
	[0, 59],
	[0, 23],
	[1, 31],
	[1, 12],
	[0, 7]
];

function num(s: string, lo: number, hi: number): number | null {
	if (!/^[0-9]{1,2}$/.test(s)) return null;
	const n = Number(s);
	return n >= lo && n <= hi ? n : null;
}

function validField(f: string, lo: number, hi: number): boolean {
	if (!/^[0-9*,/-]+$/.test(f)) return false;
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

export function validSchedule(s: string): boolean {
	if ((SPECIALS as readonly string[]).includes(s)) return true;
	const f = s.split(' ');
	return f.length === 5 && f.every((x, i) => validField(x, RANGES[i][0], RANGES[i][1]));
}

const segPat = '[A-Za-z0-9_-][A-Za-z0-9._-]{0,63}';
const scriptRe = new RegExp(`^(?:${segPat}/){0,7}[A-Za-z0-9_-][A-Za-z0-9._-]{0,59}\\.php$`);
export const validScript = (p: string) => scriptRe.test(p);

export const cronSchema = z
	.object({
		schedule: z.string().refine(validSchedule, 'must be five numeric cron fields or @hourly, @daily, @weekly, @monthly, @yearly'),
		kind: z.enum(['php', 'artisan']),
		script: z.string(),
		enabled: z.boolean()
	})
	.superRefine((v, ctx) => {
		if (v.kind === 'php' && !validScript(v.script))
			ctx.addIssue({ code: 'custom', path: ['script'], message: 'must be a .php path inside the site, like scripts/job.php' });
		if (v.kind === 'artisan' && v.script !== '')
			ctx.addIssue({ code: 'custom', path: ['script'], message: 'must be empty for Laravel schedule:run' });
	});
