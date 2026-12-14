import { STATE_LABEL, type ToolJobStatus } from '#lib/api/tools.js';
import { requestError } from '#lib/errors.js';
import type { InvalidatePolicy } from '#lib/action-runner.js';
import type { JobPollOptions, JobPollResult } from '#lib/jobs.svelte.js';

type JobStatus = Omit<ToolJobStatus, 'secrets'>;

export type JobPollOk = { kind: 'ok'; status: JobStatus };
export type JobPollFailure =
	| { kind: 'failed' | 'timeout'; status: JobStatus }
	| { kind: 'gone' }
	| { kind: 'error'; message: string };

export type JobPoller = {
	start: (jobId: string, opts?: JobPollOptions) => Promise<JobPollResult>;
};

export type JobActionErrorContext =
	| { phase: 'start'; error: unknown }
	| { phase: 'poll'; result: JobPollFailure }
	| { phase: 'refresh'; error: unknown; result: JobPollOk };

export type JobActionOptions<TStart extends { job: string } = { job: string }> = {
	/** Starts the job and returns its job id. */
	start: () => Promise<TStart>;
	/** Poller used to wait for the job to finish. */
	poller: JobPoller;
	/** Label used in failed/timeout error messages (defaults to `'Job'`). */
	label?: string;
	/** Options forwarded to `poller.start`. */
	pollOptions?: JobPollOptions;
	/** Called when `busy` state changes. */
	busy?: (busy: boolean) => void;
	/** Called with the start response before polling begins (e.g. close a confirmation modal). */
	onStarted?: (started: TStart) => void;
	/** Called when the job finishes with `'ok'`. */
	onSuccess?: (result: JobPollOk) => void;
	/** Called when starting, polling, or refreshing fails (not called on `'cancelled'`). */
	onError?: (message: string, context: JobActionErrorContext) => void;
	/** Refreshes view data after the job finishes (skipped on `'cancelled'`). */
	refresh?: () => Promise<unknown>;
	/**
	 * When to call `refresh`:
	 * - `'success'` (default): only when `result.kind === 'ok'`.
	 * - `'always'`: on any non-cancelled poll outcome.
	 * - `'never'`: never call `refresh`.
	 */
	invalidate?: InvalidatePolicy;
	/** Prefix prepended if `refresh()` throws (e.g. `'Could not refresh PHP versions. '`). */
	refreshErrorPrefix?: string;
};

export type JobActionOutcome =
	| { kind: 'ok'; result: JobPollOk; refreshError?: string }
	| { kind: 'failed'; result: JobPollFailure; error: string }
	| { kind: 'start-error'; error: string }
	| { kind: 'cancelled' };

/** Formats a non-ok, non-cancelled poll result into a user-facing error message. */
export function jobResultError(result: JobPollFailure, label = 'Job'): string {
	switch (result.kind) {
		case 'failed':
		case 'timeout':
			return `${label} ${STATE_LABEL[result.kind].toLowerCase()}`;
		case 'gone':
			return 'Job no longer exists';
		case 'error':
			return result.message;
	}
}

/**
 * Coordinates starting a tool job, polling it to completion, refreshing view data,
 * and reporting start/poll/refresh errors.
 */
export async function runJobActionCore<TStart extends { job: string } = { job: string }>(
	opts: JobActionOptions<TStart>
): Promise<JobActionOutcome> {
	const policy = opts.invalidate ?? 'success';
	const label = opts.label ?? 'Job';
	opts.busy?.(true);
	try {
		let started: TStart;
		try {
			started = await opts.start();
		} catch (e) {
			const error = requestError(e);
			opts.onError?.(error, { phase: 'start', error: e });
			return { kind: 'start-error', error };
		}

		opts.onStarted?.(started);

		const result = await opts.poller.start(started.job, opts.pollOptions);
		if (result.kind === 'cancelled') {
			return { kind: 'cancelled' };
		}

		if (result.kind === 'ok') {
			const okResult: JobPollOk = { kind: 'ok', status: result.status };
			let refreshError: string | undefined;
			if (opts.refresh && policy !== 'never') {
				try {
					await opts.refresh();
				} catch (e) {
					refreshError = (opts.refreshErrorPrefix ?? '') + requestError(e);
					opts.onError?.(refreshError, { phase: 'refresh', error: e, result: okResult });
				}
			}
			opts.onSuccess?.(okResult);
			return refreshError !== undefined
				? { kind: 'ok', result: okResult, refreshError }
				: { kind: 'ok', result: okResult };
		}

		const failedResult = result as JobPollFailure;
		const error = jobResultError(failedResult, label);
		if (opts.refresh && policy === 'always') {
			try {
				await opts.refresh();
			} catch {
				// Callers using 'always' (e.g. inventory reloads) report their own refresh errors.
			}
		}
		opts.onError?.(error, { phase: 'poll', result: failedResult });
		return { kind: 'failed', result: failedResult, error };
	} finally {
		opts.busy?.(false);
	}
}
