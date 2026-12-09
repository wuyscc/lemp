import { ApiError } from '#lib/api/client.js';
import { getDbLive, getDbServer, syncDbRegistry, type DbLive } from '#lib/api/databases.js';

async function sync(fetch: typeof globalThis.fetch) {
	const info = await getDbServer(fetch);
	let syncError: string | null = null;
	let live: DbLive | null = null;
	if (info.engine) {
		try {
			live = await syncDbRegistry(fetch);
		} catch (err) {
			syncError = err instanceof Error && err.message ? err.message : 'An unexpected error occurred.';
			// A registry write error can still leave live discovery available.
			if (err instanceof ApiError && err.status === 500) {
				live = await getDbLive(fetch).catch(() => null);
			}
		}
	}
	return { info, syncError, live };
}

export function load({ fetch, depends }) {
	depends('app:database-registry');
	return { registry: sync(fetch).then((value) => ({ value, cause: undefined }), (cause: unknown) => ({ value: null, cause })) };
}
