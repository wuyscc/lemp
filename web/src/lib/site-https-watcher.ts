import { pendingHTTPS, type SiteHTTPS } from '#lib/api/sites.js';
import type { ToolHTTPS, ToolSite } from '#lib/api/tools.js';
import { requestError } from '#lib/errors.js';

export const DEFAULT_HTTPS_POLL_MS = 2000;
export const DEFAULT_HTTPS_RETRY_MS = 4000;
export const DEFAULT_HTTPS_MAX_RETRIES = 3;

export type PollStepOutcome = 'pending' | 'ready' | 'done';

export type WatcherStatus = {
	polling: boolean;
	error: string;
	retries: number;
};

export type PollingEngineOptions = {
	poll: () => Promise<PollStepOutcome>;
	pollIntervalMs?: number;
	retryIntervalMs?: number;
	maxRetries?: number;
	setTimeout?: typeof globalThis.setTimeout;
	clearTimeout?: typeof globalThis.clearTimeout;
	onReady?: () => void | Promise<void>;
	onError?: (message: string) => void;
	onStateChange?: (status: WatcherStatus) => void;
};

/**
 * Pure polling and transition engine with generation-based cancellation,
 * bounded transient-error retries, and injectable timers.
 */
export function createHTTPSPollingEngine(opts: PollingEngineOptions) {
	const pollIntervalMs = opts.pollIntervalMs ?? DEFAULT_HTTPS_POLL_MS;
	const retryIntervalMs = opts.retryIntervalMs ?? DEFAULT_HTTPS_RETRY_MS;
	const maxRetries = opts.maxRetries ?? DEFAULT_HTTPS_MAX_RETRIES;
	const setTimer = opts.setTimeout ?? globalThis.setTimeout;
	const clearTimer = opts.clearTimeout ?? globalThis.clearTimeout;

	let generation = 0;
	let timer: ReturnType<typeof setTimeout> | undefined;
	let polling = false;
	let error = '';
	let retries = 0;

	function notify() {
		opts.onStateChange?.({ polling, error, retries });
	}

	function clearPendingTimer() {
		if (timer !== undefined) {
			clearTimer(timer);
			timer = undefined;
		}
	}

	function cancel() {
		generation++;
		clearPendingTimer();
		if (polling) {
			polling = false;
			notify();
		}
	}

	async function runStep(myGen: number) {
		if (myGen !== generation) return;
		try {
			const outcome = await opts.poll();
			if (myGen !== generation) return;
			retries = 0;
			error = '';

			if (outcome === 'pending') {
				notify();
				timer = setTimer(() => {
					timer = undefined;
					void runStep(myGen);
				}, pollIntervalMs);
				return;
			}

			polling = false;
			notify();
			if (outcome === 'ready') {
				await opts.onReady?.();
			}
		} catch (err) {
			if (myGen !== generation) return;
			if (retries < maxRetries) {
				retries++;
				notify();
				timer = setTimer(() => {
					timer = undefined;
					void runStep(myGen);
				}, retryIntervalMs);
				return;
			}
			const message = requestError(err);
			polling = false;
			error = message;
			notify();
			opts.onError?.(message);
		}
	}

	function start() {
		generation++;
		clearPendingTimer();
		const myGen = generation;
		polling = true;
		error = '';
		retries = 0;
		notify();
		void runStep(myGen);
	}

	function getState(): WatcherStatus {
		return { polling, error, retries };
	}

	return {
		start,
		cancel,
		getState
	};
}

export type SiteHTTPSWatcherOptions = {
	fetchHTTPS: () => Promise<SiteHTTPS>;
	onUpdate: (tls: SiteHTTPS) => void;
	onReady?: (tls: SiteHTTPS) => void | Promise<void>;
	onError?: (message: string) => void;
	onStateChange?: (status: WatcherStatus) => void;
	pollIntervalMs?: number;
	retryIntervalMs?: number;
	maxRetries?: number;
	setTimeout?: typeof globalThis.setTimeout;
	clearTimeout?: typeof globalThis.clearTimeout;
};

/**
 * Watches a single site's HTTPS setup status (`GET /sites/:id/https`),
 * polling while pending and firing `onReady` when setup reaches `ready`.
 */
export function createSiteHTTPSWatcher(opts: SiteHTTPSWatcherOptions) {
	let latest: SiteHTTPS | undefined;
	let activeRun = 0;

	const engine = createHTTPSPollingEngine({
		pollIntervalMs: opts.pollIntervalMs,
		retryIntervalMs: opts.retryIntervalMs,
		maxRetries: opts.maxRetries,
		setTimeout: opts.setTimeout,
		clearTimeout: opts.clearTimeout,
		onStateChange: opts.onStateChange,
		onError: opts.onError,
		poll: async () => {
			const myRun = activeRun;
			const next = await opts.fetchHTTPS();
			if (myRun !== activeRun) return 'done';
			latest = next;
			opts.onUpdate(next);
			if (pendingHTTPS(next.state)) return 'pending';
			if (next.state === 'ready') return 'ready';
			return 'done';
		},
		onReady: async () => {
			if (latest && latest.state === 'ready') {
				await opts.onReady?.(latest);
			}
		}
	});

	return {
		start() {
			activeRun++;
			engine.start();
		},
		cancel() {
			activeRun++;
			engine.cancel();
		},
		getState: engine.getState
	};
}

export type ToolHTTPSWatcherOptions = {
	fetchSite: () => Promise<ToolSite | null>;
	fetchHTTPS: () => Promise<ToolHTTPS | null>;
	onSite: (site: ToolSite | null) => void;
	onHTTPS: (https: ToolHTTPS | null) => void;
	onReady?: (https: ToolHTTPS) => void | Promise<void>;
	onError?: (message: string) => void;
	onStateChange?: (status: WatcherStatus) => void;
	pollIntervalMs?: number;
	retryIntervalMs?: number;
	maxRetries?: number;
	setTimeout?: typeof globalThis.setTimeout;
	clearTimeout?: typeof globalThis.clearTimeout;
};

/**
 * Chains `getToolSite` -> `getToolHTTPS` for resumable installer jobs,
 * with bounded transient-error retries and surfaced errors.
 */
export function createToolHTTPSWatcher(opts: ToolHTTPSWatcherOptions) {
	let latestHTTPS: ToolHTTPS | null = null;
	let activeRun = 0;

	const engine = createHTTPSPollingEngine({
		pollIntervalMs: opts.pollIntervalMs,
		retryIntervalMs: opts.retryIntervalMs,
		maxRetries: opts.maxRetries,
		setTimeout: opts.setTimeout,
		clearTimeout: opts.clearTimeout,
		onStateChange: opts.onStateChange,
		onError: opts.onError,
		poll: async () => {
			const myRun = activeRun;
			const nextSite = await opts.fetchSite();
			if (myRun !== activeRun) return 'done';
			opts.onSite(nextSite);
			if (nextSite?.state === 'pending') return 'pending';

			const setup = await opts.fetchHTTPS();
			if (myRun !== activeRun) return 'done';
			latestHTTPS = setup;
			opts.onHTTPS(setup);
			if (setup && pendingHTTPS(setup.state)) return 'pending';
			if (setup?.state === 'ready') return 'ready';
			return 'done';
		},
		onReady: async () => {
			if (latestHTTPS && latestHTTPS.state === 'ready') {
				await opts.onReady?.(latestHTTPS);
			}
		}
	});

	return {
		start() {
			activeRun++;
			engine.start();
		},
		cancel() {
			activeRun++;
			engine.cancel();
		},
		getState: engine.getState
	};
}
