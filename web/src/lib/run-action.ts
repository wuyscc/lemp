import { invalidateAll } from '$app/navigation';
import { runActionCore, type ActionOptions, type ActionResult } from '#lib/action-runner.js';

export type { InvalidatePolicy } from '#lib/action-runner.js';

/** `runActionCore` refreshing with `invalidateAll` unless `refresh` says otherwise. */
export function runAction<T>(fn: () => Promise<T>, o: Omit<ActionOptions<T>, 'refresh'> & { refresh?: () => Promise<unknown> } = {}): Promise<ActionResult<T>> {
	return runActionCore(fn, { ...o, refresh: o.refresh ?? invalidateAll });
}
