import { onDestroy } from 'svelte';
import { ApiError } from '#lib/api/client.js';
import { getToolJob, type ToolJobStatus, type ToolSecret } from '#lib/api/tools.js';
import { requestError } from '#lib/errors.js';

export const MAX_OUTPUT = 256 * 1024;
const DEFAULT_INTERVAL_MS = 1000;
const MAX_RETRIES = 3;

export type JobPollOptions = {
	intervalMs?: number;
	onFinish?: (st: ToolJobStatus) => void | Promise<void>;
};

export type FetchJob = (id: string, offset: number) => Promise<ToolJobStatus>;

/**
 * Reactive Svelte 5 poller for tool jobs. Handles incremental offset polling,
 * output clamping to MAX_OUTPUT, truncation tracking, one-shot secrets,
 * 404 gone state, transient error retries, and cancellation on unmount.
 */
export function createJobPoller(fetchJob: FetchJob = getToolJob) {
	let job = $state<ToolJobStatus | null>(null);
	let output = $state('');
	let truncated = $state(false);
	let error = $state('');
	let gone = $state(false);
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

	async function start(jobId: string, opts: JobPollOptions = {}): Promise<ToolJobStatus | null> {
		cancel();
		const myRun = runId;
		const intervalMs = opts.intervalMs ?? DEFAULT_INTERVAL_MS;

		job = null;
		output = '';
		truncated = false;
		error = '';
		gone = false;
		secrets = null;
		running = true;

		let offset = 0;
		let failures = 0;

		while (myRun === runId) {
			try {
				const r = await fetchJob(jobId, offset);
				if (myRun !== runId) return null;

				failures = 0;
				error = '';
				if (r.truncated) truncated = true;
				if (r.output) {
					const next = output + r.output;
					if (next.length > MAX_OUTPUT) {
						truncated = true;
						output = next.slice(-MAX_OUTPUT);
					} else {
						output = next;
					}
				}
				offset = r.next_offset;

				const { secrets: s, ...info } = r;
				const status = info as ToolJobStatus;
				job = status;

				if (r.state !== 'running') {
					if (s?.length) secrets = s;
					running = false;
					await opts.onFinish?.(status);
					return status;
				}
			} catch (e) {
				if (myRun !== runId) return null;
				if (e instanceof ApiError && e.status === 404) {
					gone = true;
					running = false;
					return null;
				}
				failures++;
				if (failures > MAX_RETRIES) {
					error = requestError(e);
					running = false;
					return null;
				}
			}

			await sleep(intervalMs);
		}

		return null;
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
		get error() {
			return error;
		},
		get gone() {
			return gone;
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
