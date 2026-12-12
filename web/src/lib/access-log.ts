// Parsing and filtering for nginx access log lines in the meow_json format
// (see internal/core/tune/apply.go). Lines in any other format stay raw.

export type AccessEntry = {
	time: string;
	host: string;
	ip: string;
	method: string;
	uri: string;
	status: number;
	bytes: number;
	seconds: number;
	referer: string;
	agent: string;
	raw: string;
};

const str = (v: unknown) => (typeof v === 'string' ? v : v == null ? '' : String(v));
const num = (v: unknown) => {
	const n = Number(v);
	return Number.isFinite(n) ? n : 0;
};

/** The entry for one log line, or null when it is not a meow_json access line. */
export function parseAccessLine(line: string): AccessEntry | null {
	if (!line.startsWith('{')) return null;
	let o: Record<string, unknown>;
	try {
		o = JSON.parse(line);
	} catch {
		return null;
	}
	if (typeof o !== 'object' || o === null || !('status' in o) || !('uri' in o)) return null;
	return {
		time: str(o.time),
		host: str(o.host),
		ip: str(o.remote_addr),
		method: str(o.method),
		uri: str(o.uri),
		status: num(o.status),
		bytes: num(o.bytes),
		seconds: num(o.request_time),
		referer: str(o.referer),
		agent: str(o.user_agent),
		raw: line
	};
}

/** True when most of the non-empty lines parse, so the table view makes sense. */
export function looksLikeAccessLog(lines: string[]): boolean {
	const sample = lines.filter((l) => l.trim() !== '').slice(-20);
	return sample.length > 0 && sample.filter((l) => parseAccessLine(l)).length * 2 >= sample.length;
}

export type StatusClass = 'all' | '2xx' | '3xx' | '4xx' | '5xx';

export function statusClass(status: number): Exclude<StatusClass, 'all'> | 'other' {
	if (status >= 200 && status < 300) return '2xx';
	if (status >= 300 && status < 400) return '3xx';
	if (status >= 400 && status < 500) return '4xx';
	if (status >= 500 && status < 600) return '5xx';
	return 'other';
}

/** Entries matching the status class and method; newest stays last. */
export function filterEntries(entries: AccessEntry[], status: StatusClass, method: string): AccessEntry[] {
	return entries.filter((e) => (status === 'all' || statusClass(e.status) === status) && (method === '' || e.method === method));
}

/** Short clock time from an ISO timestamp as written (keeps the server's offset). */
export function clockTime(iso: string): string {
	const m = /^\d{4}-\d{2}-\d{2}T(\d{2}:\d{2}:\d{2})/.exec(iso);
	return m ? m[1] : iso;
}

export function dayOf(iso: string): string {
	const m = /^(\d{4}-\d{2}-\d{2})T/.exec(iso);
	return m ? m[1] : '';
}

export function humanBytes(n: number): string {
	if (n < 1024) return `${n} B`;
	if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
	return `${(n / 1024 / 1024).toFixed(1)} MB`;
}
