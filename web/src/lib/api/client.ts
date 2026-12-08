export type FieldError = { field: string; message: string };

export class ApiError extends Error {
	constructor(
		public status: number,
		public code: string,
		message: string,
		public fields: FieldError[] = []
	) {
		super(message);
	}
}

export type Meta = { page: number; per_page: number; total: number; total_pages: number };
type Envelope<T> = { data?: T; meta?: Meta; error?: { code: string; message: string; fields?: FieldError[] } | null };

/** Calls /api/v1/<path>, unwraps the {data, meta, error} envelope, and throws ApiError on failure. */
export async function api<T>(
	method: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE',
	path: string,
	body?: unknown,
	f: typeof fetch = fetch
): Promise<T> {
	return (await request<T>(method, path, body, f)).data as T;
}

/** GET for paginated endpoints: returns the rows and the pagination meta. */
export async function apiList<T>(path: string, f: typeof fetch = fetch): Promise<{ data: T[]; meta: Meta }> {
	const env = await request<T[]>('GET', path, undefined, f);
	return { data: env.data ?? [], meta: env.meta as Meta };
}

async function request<T>(
	method: string,
	path: string,
	body: unknown,
	f: typeof fetch
): Promise<Envelope<T>> {
	// FormData is sent as is: the browser sets the multipart Content-Type with its boundary.
	const form = body instanceof FormData;
	const res = await f(`/api/v1/${path}`, {
		method,
		headers: {
			'X-Requested-With': 'meow-panel',
			...(body === undefined || form ? {} : { 'Content-Type': 'application/json' })
		},
		body: body === undefined ? undefined : form ? body : JSON.stringify(body)
	});
	let env: Envelope<T> = {};
	try {
		env = await res.json();
	} catch {
		// non-JSON response (e.g. proxy error page)
	}
	if (!res.ok || env.error) {
		const e = env.error;
		throw new ApiError(res.status, e?.code ?? 'http_error', e?.message ?? res.statusText, e?.fields ?? []);
	}
	return env;
}

/**
 * Runs a page load; when the privileged helper is down, returns `fallback` plus an `error`
 * message instead of throwing into SvelteKit's error page.
 */
export async function orHelperError<T extends object>(load: () => Promise<T>, fallback: T) {
	try {
		return { ...(await load()), error: null as string | null };
	} catch (e) {
		if (e instanceof ApiError && e.code === 'helper_unavailable') return { ...fallback, error: e.message };
		throw e;
	}
}
