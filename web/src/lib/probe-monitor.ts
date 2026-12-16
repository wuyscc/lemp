import {
	configureProbeMonitor,
	handleProbeFinding,
	loadProbeMonitor,
	type ProbeFinding,
	type ProbeMonitorConfig,
	type ProbeMonitorStatus
} from '#lib/api/host-security.js';
import { requestError } from '#lib/errors.js';

export const PROBE_PAGE_SIZE = 50;

export type ProbeMonitorSection = 'findings' | 'blocks' | 'settings';
export type ProbeMonitorMode = ProbeMonitorStatus['config']['mode'];
export type ProbeMonitorFeed = ProbeMonitorStatus['feeds'][number];
export type ProbeBlock = ProbeMonitorStatus['blocks'][number];
export type ProbeFindingAction = 'dismiss' | 'block' | 'unblock';

export const MODE_LABEL: Record<ProbeMonitorMode, string> = {
	off: 'Off',
	report: 'Report only',
	active: 'Active blocking'
};

export const MODE_VARIANT: Record<ProbeMonitorMode, 'secondary' | 'outline' | 'default'> = {
	off: 'secondary',
	report: 'outline',
	active: 'default'
};

export function normalizeAllowlist(raw: string): string[] {
	return raw.split(/\s+/).filter(Boolean);
}

export function formatAllowlist(allow: string[]): string {
	return allow.join('\n');
}

export function isFeedAwaitingUpdate(feed: Pick<ProbeMonitorFeed, 'updated'>): boolean {
	return !feed.updated || feed.updated.startsWith('0001-');
}

export function countOkFeeds(feeds: ProbeMonitorFeed[]): number {
	return feeds.filter((f) => !f.error && !isFeedAwaitingUpdate(f)).length;
}

export function feedSummaryDotClass(feeds: ProbeMonitorFeed[]): string {
	if (!feeds.length) return 'bg-muted-foreground/50';
	if (feeds.some((f) => !!f.error)) return 'bg-destructive';
	if (feeds.some((f) => isFeedAwaitingUpdate(f))) return 'bg-amber-500';
	return 'bg-ok';
}

export function feedDotClass(feed: ProbeMonitorFeed): string {
	if (feed.error) return 'bg-destructive';
	if (isFeedAwaitingUpdate(feed)) return 'bg-amber-500';
	return 'bg-ok';
}

export function feedStatusText(feed: ProbeMonitorFeed, formatTime: (stamp: string) => string): string {
	if (feed.error) return feed.error;
	if (isFeedAwaitingUpdate(feed)) return 'Awaiting first update';
	return formatTime(feed.updated!);
}

export function filterFindings(
	findings: ProbeFinding[],
	filters: { query: string; hideDismissed: boolean; exposureOnly: boolean }
): ProbeFinding[] {
	const q = filters.query.trim().toLowerCase();
	return findings.filter((f) => {
		if (filters.hideDismissed && f.dismissed) return false;
		if (filters.exposureOnly && !f.possible_exposure) return false;
		if (q) {
			const haystack = `${f.address} ${f.site} ${f.rule.replaceAll('-', ' ')}`.toLowerCase();
			if (!haystack.includes(q)) return false;
		}
		return true;
	});
}

export type ProbeMonitorState = {
	current: ProbeMonitorStatus | null;
	mode: ProbeMonitorMode;
	reputation: boolean;
	allow: string;
	offset: number;
	pageNumber: number;
	busy: boolean;
	dismissingAll: boolean;
	error: string;
	section: ProbeMonitorSection;
	query: string;
	hideDismissed: boolean;
	exposureOnly: boolean;
	feedsExpanded: boolean;
	undismissedCount: number;
	blockedAddresses: Set<string>;
	visibleFindings: ProbeFinding[];
	visibleUndismissedCount: number;
	feedsOkCount: number;
	feedSummaryDot: string;
};

type ProbeMonitorCoreState = Omit<
	ProbeMonitorState,
	| 'pageNumber'
	| 'undismissedCount'
	| 'blockedAddresses'
	| 'visibleFindings'
	| 'visibleUndismissedCount'
	| 'feedsOkCount'
	| 'feedSummaryDot'
>;

export type ProbeMonitorDeps = {
	initial?: ProbeMonitorStatus | null;
	loadStatus?: (offset: number) => Promise<ProbeMonitorStatus>;
	configure?: (config: ProbeMonitorConfig) => Promise<ProbeMonitorStatus>;
	handleFinding?: (id: string, action: ProbeFindingAction) => Promise<ProbeMonitorStatus>;
	onChange?: (state: ProbeMonitorState) => void;
};

function buildState(core: ProbeMonitorCoreState): ProbeMonitorState {
	const current = core.current;
	const visibleFindings = current
		? filterFindings(current.findings, {
				query: core.query,
				hideDismissed: core.hideDismissed,
				exposureOnly: core.exposureOnly
			})
		: [];
	const feeds = current?.feeds ?? [];

	return {
		...core,
		pageNumber: Math.floor(core.offset / PROBE_PAGE_SIZE) + 1,
		undismissedCount: current ? current.findings.filter((f) => !f.dismissed).length : 0,
		blockedAddresses: new Set((current?.blocks ?? []).map((b) => b.address)),
		visibleFindings,
		visibleUndismissedCount: visibleFindings.filter((f) => !f.dismissed).length,
		feedsOkCount: countOkFeeds(feeds),
		feedSummaryDot: feedSummaryDotClass(feeds)
	};
}

/**
 * Headless controller for ProbeMonitor: owns status hydration, pagination,
 * client-side filtering, sequential bulk-dismiss, allowlist normalization,
 * save/action busy & error state, and feed health summary.
 */
export function createProbeMonitorController(deps: ProbeMonitorDeps = {}) {
	const loadStatus = deps.loadStatus ?? ((offset: number) => loadProbeMonitor(offset));
	const configure = deps.configure ?? ((config: ProbeMonitorConfig) => configureProbeMonitor(config));
	const handleFinding =
		deps.handleFinding ?? ((id: string, action: ProbeFindingAction) => handleProbeFinding(id, action));

	let initialized = Boolean(deps.initial);
	let lastHydratedInitial: ProbeMonitorStatus | null = deps.initial ?? null;

	let state = buildState({
		current: deps.initial ?? null,
		mode: deps.initial?.config.mode ?? 'off',
		reputation: deps.initial?.config.reputation ?? false,
		allow: deps.initial ? formatAllowlist(deps.initial.config.allow) : '',
		offset: 0,
		busy: false,
		dismissingAll: false,
		error: '',
		section: 'findings',
		query: '',
		hideDismissed: true,
		exposureOnly: false,
		feedsExpanded: false
	});

	function notify() {
		deps.onChange?.(state);
	}

	function setState(patch: Partial<ProbeMonitorCoreState>) {
		state = buildState({
			current: 'current' in patch ? patch.current! : state.current,
			mode: patch.mode ?? state.mode,
			reputation: patch.reputation ?? state.reputation,
			allow: patch.allow ?? state.allow,
			offset: patch.offset ?? state.offset,
			busy: patch.busy ?? state.busy,
			dismissingAll: patch.dismissingAll ?? state.dismissingAll,
			error: patch.error ?? state.error,
			section: patch.section ?? state.section,
			query: patch.query ?? state.query,
			hideDismissed: patch.hideDismissed ?? state.hideDismissed,
			exposureOnly: patch.exposureOnly ?? state.exposureOnly,
			feedsExpanded: patch.feedsExpanded ?? state.feedsExpanded
		});
	}

	function reset(status: ProbeMonitorStatus) {
		initialized = true;
		setState({
			current: status,
			mode: status.config.mode,
			reputation: status.config.reputation,
			allow: formatAllowlist(status.config.allow),
			offset: 0
		});
	}

	async function run<T>(action: () => Promise<T>): Promise<T | undefined> {
		setState({ busy: true, error: '' });
		notify();
		try {
			return await action();
		} catch (err) {
			setState({ error: requestError(err) });
			return undefined;
		} finally {
			setState({ busy: false });
			notify();
		}
	}

	function hydrate(initial: ProbeMonitorStatus | null) {
		if (initial === lastHydratedInitial) return;
		lastHydratedInitial = initial;
		if (!initial) {
			setState({ current: null });
			notify();
			return;
		}
		if (!initialized) {
			reset(initial);
		} else {
			setState({ current: initial });
		}
		notify();
	}

	async function ensureLoaded(): Promise<boolean> {
		if (state.current || state.busy) return false;
		return refresh(0);
	}

	async function refresh(page: number): Promise<boolean> {
		const ok = await run(async () => {
			const status = await loadStatus(page);
			if (!state.current) {
				reset(status);
			} else {
				setState({ current: status, offset: page });
			}
			return true;
		});
		return ok === true;
	}

	async function save(): Promise<boolean> {
		const ok = await run(async () => {
			const status = await configure({
				mode: state.mode,
				reputation: state.reputation,
				allow: normalizeAllowlist(state.allow)
			});
			reset(status);
			return true;
		});
		return ok === true;
	}

	async function handle(id: string, action: ProbeFindingAction): Promise<boolean> {
		const ok = await run(async () => {
			await handleFinding(id, action);
			const status = await loadStatus(state.offset);
			setState({ current: status });
			return true;
		});
		return ok === true;
	}

	async function dismissVisible(): Promise<number> {
		const targets = state.visibleFindings.filter((f) => !f.dismissed);
		if (!targets.length || state.busy || state.dismissingAll) return 0;

		setState({ dismissingAll: true, busy: true, error: '' });
		notify();
		try {
			for (const finding of targets) {
				await handleFinding(finding.id, 'dismiss');
			}
			const status = await loadStatus(state.offset);
			setState({ current: status });
			return targets.length;
		} catch (err) {
			setState({ error: requestError(err) });
			return 0;
		} finally {
			setState({ dismissingAll: false, busy: false });
			notify();
		}
	}

	function resetFilters() {
		setState({ query: '', hideDismissed: false, exposureOnly: false });
		notify();
	}

	function setSection(section: ProbeMonitorSection) {
		setState({ section });
		notify();
	}

	function setQuery(query: string) {
		setState({ query });
		notify();
	}

	function setHideDismissed(hideDismissed: boolean) {
		setState({ hideDismissed });
		notify();
	}

	function setExposureOnly(exposureOnly: boolean) {
		setState({ exposureOnly });
		notify();
	}

	function toggleFeedsExpanded() {
		setState({ feedsExpanded: !state.feedsExpanded });
		notify();
	}

	function setMode(mode: ProbeMonitorMode) {
		setState({ mode });
		notify();
	}

	function setReputation(reputation: boolean) {
		setState({ reputation });
		notify();
	}

	function setAllow(allow: string) {
		setState({ allow });
		notify();
	}

	return {
		get state() {
			return state;
		},
		hydrate,
		ensureLoaded,
		refresh,
		save,
		handle,
		dismissVisible,
		resetFilters,
		setSection,
		setQuery,
		setHideDismissed,
		setExposureOnly,
		toggleFeedsExpanded,
		setMode,
		setReputation,
		setAllow
	};
}
