import type { ReleaseApproval, ReleaseNotes, ReleaseStatus, SelfUpdateStart, SelfUpdateStatus } from '#lib/api/system.js';

export type ReleaseTone = 'ok' | 'update' | 'error' | 'neutral';

export const updateCommand = 'sudo meow update';
export const RELEASE_CHECK_INTERVAL_MS = 12 * 60 * 60 * 1000;
export const SELF_UPDATE_POLL_INTERVAL_MS = 2000;
export const SELF_UPDATE_MAX_ATTEMPTS = 45;

/** The first line of the version popover: what the person needs to know now. */
export function releaseHeadline(release: ReleaseStatus | undefined, failed: boolean): { tone: ReleaseTone; text: string } {
	if (release?.status === 'update_available') {
		const latest = release.latest ? (release.latest.startsWith('v') ? release.latest : `v${release.latest}`) : '';
		return { tone: 'update', text: latest ? `${latest} available` : 'Update available' };
	}
	if (failed) return { tone: 'error', text: 'Could not check' };
	switch (release?.status) {
		case 'up_to_date': return { tone: 'ok', text: 'Up to date' };
		case 'ahead': return { tone: 'neutral', text: 'Running a newer version' };
		case 'development': return { tone: 'neutral', text: 'Development build' };
		default: return { tone: 'neutral', text: 'Not checked yet' };
	}
}

/** The server's clock now: its reported time plus what elapsed locally since the response, so client clock skew does not distort relative times. */
export function serverNow(serverTime: string | undefined, receivedAt: number, clientNow: number): number {
	const t = serverTime ? Date.parse(serverTime) : NaN;
	return Number.isNaN(t) ? clientNow : t + Math.max(0, clientNow - receivedAt);
}

export type SelfUpdatePollOutcome =
	| { ok: true; version: string }
	| { ok: false; reason: 'timeout' | 'failed' | 'interrupted' };

/**
 * Polls `readStatus` while meow-panel restarts after a self-update, tolerating
 * temporary connection and gateway errors until this attempt finishes.
 */
export async function pollUntilUpdated(
	targetVersion: string,
	readStatus: () => Promise<SelfUpdateStatus>,
	wait: () => Promise<void>,
	maxAttempts = 45
): Promise<SelfUpdatePollOutcome> {
	for (let i = 0; i < maxAttempts; i++) {
		await wait();
		try {
			const s = await readStatus();
			if (s.version !== targetVersion) continue;
			if (s.state === 'completed') return { ok: true, version: s.version };
			if (s.state === 'failed' || s.state === 'interrupted') return { ok: false, reason: s.state };
		} catch {
			// The helper and panel may still be restarting.
		}
	}
	return { ok: false, reason: 'timeout' };
}

export type ReleaseSchedulerState = {
	release: ReleaseStatus | undefined;
	loading: boolean;
	checking: boolean;
	failed: boolean;
	receivedAt: number;
};

export type TimerHandle = ReturnType<typeof setTimeout>;

export type ReleaseSchedulerDeps = {
	getReleaseStatus: () => Promise<ReleaseStatus>;
	checkRelease: (mode: 'if_due' | 'force') => Promise<ReleaseStatus>;
	now?: () => number;
	isHidden?: () => boolean;
	setTimeout?: (fn: () => void, ms: number) => TimerHandle;
	clearTimeout?: (handle: TimerHandle) => void;
	intervalMs?: number;
	onChange?: (state: ReleaseSchedulerState) => void;
};

/**
 * Pure release-status polling scheduler. Tracks initial load, manual/due checks,
 * server-clock-based next-check scheduling, visibility gating, and stale-result
 * preservation on failed checks.
 */
export function createReleaseScheduler(deps: ReleaseSchedulerDeps) {
	const now = deps.now ?? (() => Date.now());
	const isHidden = deps.isHidden ?? (() => false);
	const setTimer = deps.setTimeout ?? ((fn, ms) => setTimeout(fn, ms));
	const clearTimer = deps.clearTimeout ?? ((handle) => clearTimeout(handle));
	const intervalMs = deps.intervalMs ?? RELEASE_CHECK_INTERVAL_MS;

	let state: ReleaseSchedulerState = {
		release: undefined,
		loading: true,
		checking: false,
		failed: false,
		receivedAt: now()
	};
	let mounted = false;
	let timer: TimerHandle | undefined;
	let nextCheck = 0;

	function notify() {
		deps.onChange?.({ ...state });
	}

	function resetTimer() {
		if (timer !== undefined) {
			clearTimer(timer);
			timer = undefined;
		}
	}

	function schedule() {
		resetTimer();
		if (!mounted || isHidden() || state.loading || state.checking) return;
		timer = setTimer(() => void check('if_due'), Math.max(0, nextCheck - now()));
	}

	function apply(result: ReleaseStatus) {
		const t = now();
		const previous = state.release;
		const release =
			result.check_failed && !result.checked_at && previous?.checked_at && previous.current === result.current
				? { ...previous, check_failed: true, next_check_at: result.next_check_at, server_time: result.server_time }
				: result;
		// Use the server timestamps to schedule the interval, keeping the local
		// clock from repeatedly retrying if it is ahead of the server.
		const remaining = result.next_check_at ? Date.parse(result.next_check_at) - Date.parse(result.server_time) : 0;
		nextCheck = t + Math.max(0, remaining || 0);
		state = {
			...state,
			release,
			failed: result.check_failed,
			receivedAt: t
		};
		notify();
	}

	async function check(mode: 'if_due' | 'force') {
		if (!mounted || state.checking || state.loading) return;
		resetTimer();
		state = { ...state, checking: true };
		notify();
		try {
			const result = await deps.checkRelease(mode);
			if (!mounted) return;
			apply(result);
		} catch {
			if (!mounted) return;
			nextCheck = now() + intervalMs;
			state = { ...state, failed: true };
			notify();
		} finally {
			if (mounted) {
				state = { ...state, checking: false };
				notify();
				schedule();
			}
		}
	}

	async function start() {
		mounted = true;
		try {
			const result = await deps.getReleaseStatus();
			if (mounted) apply(result);
		} catch {
			if (!mounted) return;
			nextCheck = now() + intervalMs;
			state = { ...state, failed: true };
			notify();
		} finally {
			if (mounted) {
				state = { ...state, loading: false };
				notify();
				schedule();
			}
		}
	}

	function stop() {
		mounted = false;
		resetTimer();
	}

	return {
		get state() {
			return state;
		},
		start,
		stop,
		schedule,
		check
	};
}

export type SelfUpdatePhase = 'confirm' | 'restarting' | 'timeout' | 'failed';

export type SelfUpdateState = {
	open: boolean;
	notesLoading: boolean;
	notesData: ReleaseNotes | null;
	updating: boolean;
	phase: SelfUpdatePhase;
	unit: string;
	error: string;
};

export type SelfUpdateDeps = {
	getReleaseNotes: () => Promise<ReleaseNotes>;
	startSelfUpdate: (approval: ReleaseApproval) => Promise<SelfUpdateStart>;
	getSelfUpdateStatus: (id: string) => Promise<SelfUpdateStatus>;
	wait?: () => Promise<void>;
	maxAttempts?: number;
	formatError?: (err: unknown) => string;
	onUpdated?: (version: string) => void;
	onChange?: (state: SelfUpdateState) => void;
};

/**
 * Guarded self-update modal and transition state machine.
 * Prevents closing the modal while an update is in flight and guards
 * `confirm()` against concurrent or non-confirm-phase invocations.
 */
export function createSelfUpdateController(deps: SelfUpdateDeps) {
	const wait = deps.wait ?? (() => new Promise<void>((resolve) => setTimeout(resolve, SELF_UPDATE_POLL_INTERVAL_MS)));
	const maxAttempts = deps.maxAttempts ?? SELF_UPDATE_MAX_ATTEMPTS;
	const formatError = deps.formatError ?? ((e: unknown) => (e instanceof Error ? e.message : String(e)));

	let state: SelfUpdateState = {
		open: false,
		notesLoading: false,
		notesData: null,
		updating: false,
		phase: 'confirm',
		unit: '',
		error: ''
	};
	let openSeq = 0;

	function notify() {
		deps.onChange?.({ ...state });
	}

	async function openModal(release?: Pick<ReleaseStatus, 'latest' | 'release_url'>) {
		if (state.updating) return;
		const myOpen = ++openSeq;
		state = {
			open: true,
			notesLoading: true,
			notesData: null,
			updating: false,
			phase: 'confirm',
			unit: '',
			error: ''
		};
		notify();
		try {
			const notes = await deps.getReleaseNotes();
			if (myOpen !== openSeq || !state.open) return;
			state = { ...state, notesData: notes };
		} catch {
			if (myOpen !== openSeq || !state.open) return;
			state = {
				...state,
				notesData: {
					version: release?.latest ?? '',
					release_url: release?.release_url,
					notes: '',
					notes_unavailable: true
				}
			};
		} finally {
			if (myOpen === openSeq) {
				state = { ...state, notesLoading: false };
				notify();
			}
		}
	}

	function setOpen(next: boolean) {
		if (!next && state.updating) return;
		if (next === state.open) return;
		if (!next) {
			openSeq++;
			state = { ...state, open: false, notesLoading: false };
			notify();
			return;
		}
		state = { ...state, open: true };
		notify();
	}

	async function confirm() {
		const notes = state.notesData;
		if (state.updating || !state.open || state.phase !== 'confirm' || state.notesLoading || !notes?.version || !notes.sha256) return;
		state = { ...state, updating: true, error: '' };
		notify();
		try {
			const started = await deps.startSelfUpdate({ version: notes.version, sha256: notes.sha256 });
			state = { ...state, unit: started.unit, phase: 'restarting' };
			notify();
			const outcome = await pollUntilUpdated(
				notes.version,
				() => deps.getSelfUpdateStatus(started.id),
				wait,
				maxAttempts
			);
			if (outcome.ok) {
				deps.onUpdated?.(outcome.version);
				return;
			}
			state = {
				...state,
				phase: outcome.reason === 'timeout' ? 'timeout' : 'failed',
				error: outcome.reason === 'interrupted' ? 'The update stopped before it could report a result.' : 'The update failed.'
			};
			notify();
		} catch (e) {
			state = { ...state, error: formatError(e) };
			notify();
		} finally {
			state = { ...state, updating: false };
			notify();
		}
	}

	return {
		get state() {
			return state;
		},
		openModal,
		setOpen,
		confirm
	};
}
