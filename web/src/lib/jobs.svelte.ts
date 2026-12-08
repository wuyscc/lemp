import { onDestroy } from 'svelte';
import { ApiError } from '#lib/api/client.js';
import { getToolJob, STATE_LABEL, type JobState, type ToolJobStatus, type ToolSecret } from '#lib/api/tools.js';
import { requestError } from '#lib/errors.js';

export const MAX_OUTPUT = 256 * 1024;
const DEFAULT_INTERVAL_MS = 1000;
const MAX_RETRIES = 3;

type JobStatus = Omit<ToolJobStatus, 'secrets'>;

export type JobPollResult =
	| { kind: Exclude<JobState, 'running'>; status: JobStatus }
	| { kind: 'gone' }
	| { kind: 'error'; message: string }
	| { kind: 'cancelled' };

export type JobPollOptions = { intervalMs?: number };

export type FetchJob = (id: string, offset: number) => Promise<ToolJobStatus>;

/**
 * Reactive Svelte 5 poller for tool jobs. Handles incremental offset polling,
 * output clamping to MAX_OUTPUT, truncation tracking, one-shot secrets,
 * 404 gone state, transient error retries, and cancellation on unmount.
 */
export function createJobPoller(fetchJob: FetchJob = getToolJob) {
	let job = $state<JobStatus | null>(null);
	let output = $state('');
	let truncated = $state(false);
	let result = $state<JobPollResult | null>(null);
	let secrets = $state<ToolSecret[] | null>(null);
	let running = $state(false);

	let runId = 0;
	let timer: ReturnType<typeof setTimeout> | undefined;
	let wake: (() => void) | undefined;

	function cancel() {
		runId++;
		if (timer !== undefined) {
			clearTimeout(timer);
			timer = undefined;
		}
		if (wake) {
			const w = wake;
			wake = undefined;
			w();
		}
		running = false;
	}

	function sleep(ms: number): Promise<void> {
		return new Promise((resolve) => {
			wake = resolve;
			timer = setTimeout(() => {
				timer = undefined;
				wake = undefined;
				resolve();
			}, ms);
		});
	}

	function finish(outcome: JobPollResult): JobPollResult {
		running = false;
		result = outcome;
		return outcome;
	}

	async function start(jobId: string, opts: JobPollOptions = {}): Promise<JobPollResult> {
		cancel();
		const myRun = runId;
		const intervalMs = opts.intervalMs ?? DEFAULT_INTERVAL_MS;

		job = null;
		output = '';
		truncated = false;
		result = null;
		secrets = null;
		running = true;

		let offset = 0;
		let failures = 0;

		while (myRun === runId) {
			let response: ToolJobStatus;
			try {
				response = await fetchJob(jobId, offset);
				if (
					!response ||
					!Object.hasOwn(STATE_LABEL, response.state) ||
					typeof response.output !== 'string' ||
					!Number.isSafeInteger(response.next_offset)
				) {
					throw new Error('Invalid job status response');
				}
			} catch (e) {
				if (myRun !== runId) break;
				if (e instanceof ApiError && e.status === 404) return finish({ kind: 'gone' });
				if (++failures > MAX_RETRIES) return finish({ kind: 'error', message: requestError(e) });
				await sleep(intervalMs);
				continue;
			}

			if (myRun !== runId) break;
			failures = 0;
			const { secrets: receivedSecrets, ...status } = response;
			const next = output + status.output;
			truncated ||= status.truncated || next.length > MAX_OUTPUT;
			output = next.slice(-MAX_OUTPUT);
			offset = status.next_offset;
			job = status;

			if (status.state !== 'running') {
				if (receivedSecrets?.length) secrets = receivedSecrets;
				return finish({ kind: status.state, status });
			}

			await sleep(intervalMs);
		}

		return { kind: 'cancelled' };
	}

	try {
		onDestroy(cancel);
	} catch {
		// Outside component initialization; caller can invoke cancel() manually.
	}

	return {
		get job() {
			return job;
		},
		get output() {
			return output;
		},
		get truncated() {
			return truncated;
		},
		get result() {
			return result;
		},
		get secrets() {
			return secrets;
		},
		get running() {
			return running;
		},
		start,
		cancel
	};
}
