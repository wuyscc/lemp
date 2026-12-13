import { ApiError } from '#lib/api/client.js';
import { NETWORK_ERROR, requestError } from '#lib/errors.js';

/** How long to wait before re-reading the zone after a dropped save (covers an nginx restart). */
export const RECONCILE_DELAY_MS = 6000;

export type SaveOutcome = { ok: true; message: string } | { ok: false; error: string };

/** The success text for a saved zone; it warns when nginx restarts shortly. */
export function timezoneSavedMessage(zone: string, nginxRestarting: boolean): string {
	return nginxRestarting
		? `Timezone set to ${zone}. Nginx restarts in a few seconds, so the panel may reconnect.`
		: `Timezone set to ${zone}.`;
}

/**
 * True when the save failed below the API: the browser's fetch threw, or a
 * proxy answered with its own error page (no JSON envelope) because nginx or
 * the panel dropped the connection.
 */
export function droppedConnection(e: unknown): boolean {
	if (!(e instanceof ApiError)) return true;
	return e.code === 'http_error' && (e.status === 502 || e.status === 503 || e.status === 504);
}

/**
 * Decides what a failed timezone save shows. An API error is shown as is. A
 * dropped connection (an older helper restarts nginx before it replies, or a
 * proxy cut the request) is checked once: after `wait`, the current zone is
 * read again, and if it is the selected one the save is reported as done.
 */
export async function reconcileTimezoneSave(
	zone: string,
	err: unknown,
	readZone: () => Promise<string>,
	wait: () => Promise<void>
): Promise<SaveOutcome> {
	if (!droppedConnection(err)) return { ok: false, error: requestError(err) };
	await wait();
	try {
		if ((await readZone()) === zone) return { ok: true, message: timezoneSavedMessage(zone, true) };
	} catch {
		// still unreachable: report the original failure
	}
	return { ok: false, error: err instanceof ApiError ? requestError(err) : NETWORK_ERROR };
}
