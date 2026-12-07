import { api } from './client.js';

export type CronKind = 'php' | 'artisan';

export type CronEntry = {
	id: number;
	schedule: string;
	kind: CronKind;
	script: string;
	enabled: boolean;
	command: string;
	created_at: string;
	updated_at: string;
};

export const KIND_LABEL: Record<CronKind, string> = { php: 'PHP script', artisan: 'Laravel schedule:run' };

export const PRESETS: { value: string; label: string }[] = [
	{ value: '* * * * *', label: 'Every minute' },
	{ value: '*/5 * * * *', label: 'Every 5 minutes' },
	{ value: '*/15 * * * *', label: 'Every 15 minutes' },
	{ value: '@hourly', label: 'Hourly' },
	{ value: '@daily', label: 'Daily at midnight' },
	{ value: '0 3 * * *', label: 'Daily at 03:00' },
	{ value: '@weekly', label: 'Weekly (Sunday midnight)' },
	{ value: '@monthly', label: 'Monthly (1st, midnight)' }
];
export const CUSTOM = 'custom';

const DAYS = ['Sunday', 'Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday', 'Sunday'];
const MONTHS = ['', 'January', 'February', 'March', 'April', 'May', 'June', 'July', 'August', 'September', 'October', 'November', 'December'];
const SPECIAL_TEXT: Record<string, string> = {
	'@hourly': 'Every hour, on the hour',
	'@daily': 'Every day at 00:00',
	'@weekly': 'Every Sunday at 00:00',
	'@monthly': 'On the 1st of every month at 00:00',
	'@yearly': 'Every January 1st at 00:00'
};
const pad = (n: string) => n.padStart(2, '0');

// One field to words: "*" -> any, "*/n" -> every n, "a-b", "a,b".
function field(f: string, unit: string, name?: (n: number) => string): string {
	const label = (s: string) => (name ? name(Number(s)) : s);
	return f
		.split(',')
		.map((p) => {
			const [base, step] = p.split('/');
			const range = base === '*' ? `every ${unit}` : base.includes('-') ? base.split('-').map(label).join(' to ') : label(base);
			return step ? `${range}, every ${step} ${unit}s` : range;
		})
		.join(' and ');
}

/** Human-readable text for a schedule the API accepts (see validSchedule). */
export function describeSchedule(s: string): string {
	if (SPECIAL_TEXT[s]) return SPECIAL_TEXT[s];
	const f = s.split(' ');
	if (f.length !== 5) return '';
	const [min, hour, dom, mon, dow] = f;
	const simple = /^[0-9]{1,2}$/;
	let when: string;
	if (simple.test(min) && simple.test(hour)) when = `at ${pad(hour)}:${pad(min)}`;
	else if (min === '*' && hour === '*') when = 'every minute';
	else if (hour === '*' && min.startsWith('*/') && !min.includes(',')) when = `every ${min.slice(2)} minutes`;
	else if (hour === '*' && simple.test(min)) when = `at minute ${min} of every hour`;
	else when = `minute: ${field(min, 'minute')}; hour: ${field(hour, 'hour')}`;
	const parts = [when];
	if (dom !== '*') parts.push(`on day ${field(dom, 'day')} of the month`);
	if (mon !== '*') parts.push(`in ${field(mon, 'month', (n) => MONTHS[n] ?? String(n))}`);
	if (dow !== '*') parts.push(`on ${field(dow, 'day', (n) => DAYS[n] ?? String(n))}`);
	const text = parts.join(', ');
	return text.charAt(0).toUpperCase() + text.slice(1);
}

export const listCronEntries = (siteId: number, f: typeof fetch = fetch) =>
	api<CronEntry[]>('GET', `sites/${siteId}/cron`, undefined, f);
export const createCronEntry = (siteId: number, body: unknown, f: typeof fetch = fetch) =>
	api<void>('POST', `sites/${siteId}/cron`, body, f);
export const updateCronEntry = (siteId: number, id: number, body: unknown, f: typeof fetch = fetch) =>
	api<void>('PUT', `sites/${siteId}/cron/${id}`, body, f);
export const deleteCronEntry = (siteId: number, id: number, f: typeof fetch = fetch) =>
	api<void>('DELETE', `sites/${siteId}/cron/${id}`, undefined, f);
