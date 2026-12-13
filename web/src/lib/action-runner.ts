import { requestError } from '#lib/errors.js';

/**
 * When to refresh server data after an action:
 * - 'success': only when the call succeeded (default).
 * - 'always': also after a failure, for actions whose failure can still have
 *   changed server state (a restart that half-applied, a row that may be stale).
 * - 'never': the caller refreshes itself, or nothing on screen depends on it.
 */
export type InvalidatePolicy = 'success' | 'always' | 'never';

export type ActionOptions<T> = {
	busy?: (busy: boolean) => void;
	/** Receives the formatted message (see `errorPrefix`) and the raw error. */
	onError?: (message: string, e: unknown) => void;
	/** Runs after busy is cleared and before the refresh, e.g. close a dialog or toast. */
	onSuccess?: (value: T) => void;
	invalidate?: InvalidatePolicy;
	/** Called per the invalidate policy; the Svelte wrapper defaults it to `invalidateAll`. */
	refresh: () => Promise<unknown>;
	/** Prepended to the formatted error, e.g. `"nginx: "`. */
	errorPrefix?: string;
};

export type ActionResult<T> = { ok: true; value: T } | { ok: false; error: string };

/** Busy flag, error formatting and the refresh policy that every row action shares. */
export async function runActionCore<T>(fn: () => Promise<T>, o: ActionOptions<T>): Promise<ActionResult<T>> {
	const policy = o.invalidate ?? 'success';
	o.busy?.(true);
	let value: T;
	try {
		value = await fn();
	} catch (e) {
		const error = (o.errorPrefix ?? '') + requestError(e);
		o.busy?.(false);
		o.onError?.(error, e);
		if (policy === 'always') await o.refresh();
		return { ok: false, error };
	}
	o.busy?.(false);
	o.onSuccess?.(value);
	if (policy !== 'never') await o.refresh();
	return { ok: true, value };
}
