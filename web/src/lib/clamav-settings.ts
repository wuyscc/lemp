import {
	clamAVJobHref,
	getClamAV,
	setClamAV,
	startClamAVInstall,
	startClamAVScan,
	startClamAVUpdate,
	type ClamAVConfig,
	type ClamAVFeed,
	type ClamAVJob,
	type ClamAVScanTime,
	type ClamAVStatus
} from '#lib/api/host-security.js';
import { requestError } from '#lib/errors.js';

export const maxScanTimes = 12;
export const POLL_INTERVAL_MS = 3000;
export const hours24 = Array.from({ length: 24 }, (_, i) => i);
export const minutes60 = Array.from({ length: 60 }, (_, i) => i);

export const pad2 = (n: number) => String(n).padStart(2, '0');

export const FEED_NAMES: Record<string, string> = {
	talos: 'Cisco Talos',
	interserver: 'InterServer',
	lmd: 'Linux Malware Detect'
};

export const JOB_NAMES: Record<ClamAVJob['kind'], string> = {
	install: 'Installation',
	update: 'Signature update',
	scan: 'Site scan',
	daily: 'Daily update and scan'
};

export function configTimes(cfg: ClamAVConfig): ClamAVScanTime[] {
	if (cfg.times?.length) return cfg.times.map((t) => ({ hour: t.hour, minute: t.minute }));
	return [{ hour: cfg.hour, minute: cfg.minute }];
}

export function sameTimes(a: ClamAVScanTime[], b: ClamAVScanTime[]): boolean {
	return a.length === b.length && a.every((t, i) => t.hour === b[i].hour && t.minute === b[i].minute);
}

export function jobDotClass(state: ClamAVJob['state']): string {
	if (state === 'completed') return 'bg-ok';
	if (state === 'running') return 'bg-primary motion-safe:animate-pulse';
	return 'bg-destructive';
}

export function feedDotClass(status: string, enabled: boolean, err?: string): string {
	if (!enabled) return 'bg-muted-foreground/50';
	if (err) return 'bg-destructive';
	return status === 'current' ? 'bg-ok' : 'bg-amber-500';
}

export function feedStatusLabel(feed: Pick<ClamAVFeed, 'enabled' | 'error' | 'status'>): string {
	if (!feed.enabled) return 'Disabled';
	if (feed.error) return 'Update failed';
	return feed.status;
}

export function clamavVersionLabel(version: string): string {
	return version.split('/')[0] || 'ClamAV installed';
}

export type ClamAVAction = 'install' | 'update' | 'scan';

export type ClamAVSettingsState = {
	current: ClamAVStatus;
	daily: boolean;
	times: ClamAVScanTime[];
	interserver: boolean;
	lmd: boolean;
	pickedDomain: string;
	busy: boolean;
	error: string;
	jobs: ClamAVJob[];
	running: boolean;
	actionsDisabled: boolean;
	installRunning: boolean;
	updateRunning: boolean;
	scanRunning: boolean;
	changed: boolean;
};

type ClamAVSettingsCoreState = Omit<
	ClamAVSettingsState,
	'jobs' | 'running' | 'actionsDisabled' | 'installRunning' | 'updateRunning' | 'scanRunning' | 'changed'
>;

export type ClamAVSettingsDeps = {
	initial: ClamAVStatus;
	getStatus?: () => Promise<ClamAVStatus>;
	saveConfig?: (body: ClamAVConfig) => Promise<ClamAVStatus>;
	startInstall?: () => Promise<{ job: string }>;
	startUpdate?: () => Promise<{ job: string }>;
	startScan?: (domain: string) => Promise<{ job: string }>;
	navigate?: (href: string) => Promise<void> | void;
	pollIntervalMs?: number;
	setInterval?: (fn: () => void, ms: number) => ReturnType<typeof globalThis.setInterval>;
	clearInterval?: (id: ReturnType<typeof globalThis.setInterval>) => void;
	onChange?: (state: ClamAVSettingsState) => void;
};

function buildState(core: ClamAVSettingsCoreState): ClamAVSettingsState {
	const jobs = core.current.jobs ?? [];
	const running = jobs.some((job) => job.state === 'running');
	const actionsDisabled = core.busy || running;
	const installRunning = jobs.some((job) => job.kind === 'install' && job.state === 'running');
	const updateRunning = jobs.some((job) => job.kind === 'update' && job.state === 'running');
	const scanRunning = jobs.some((job) => (job.kind === 'scan' || job.kind === 'daily') && job.state === 'running');
	const changed =
		core.daily !== core.current.config.daily ||
		core.interserver !== core.current.config.interserver ||
		core.lmd !== core.current.config.lmd ||
		!sameTimes(core.times, configTimes(core.current.config));

	return {
		...core,
		jobs,
		running,
		actionsDisabled,
		installRunning,
		updateRunning,
		scanRunning,
		changed
	};
}

/**
 * Headless controller for ClamAVSettings: owns the 3s status polling loop
 * (with injectable timer/interval adapter and re-entrancy/cancel guards),
 * multi-time schedule editing, job dispatch, and configuration persistence.
 */
export function createClamAVSettingsController(deps: ClamAVSettingsDeps) {
	const getStatus = deps.getStatus ?? (() => getClamAV());
	const saveConfig = deps.saveConfig ?? ((body: ClamAVConfig) => setClamAV(body));
	const startInstall = deps.startInstall ?? (() => startClamAVInstall());
	const startUpdate = deps.startUpdate ?? (() => startClamAVUpdate());
	const startScan = deps.startScan ?? ((domain: string) => startClamAVScan(domain));
	const pollIntervalMs = deps.pollIntervalMs ?? POLL_INTERVAL_MS;
	const setIntervalFn =
		deps.setInterval ?? ((fn: () => void, ms: number) => globalThis.setInterval(fn, ms));
	const clearIntervalFn =
		deps.clearInterval ?? ((id: ReturnType<typeof globalThis.setInterval>) => globalThis.clearInterval(id));

	let lastHydratedInitial = deps.initial;
	let intervalId: ReturnType<typeof globalThis.setInterval> | null = null;
	let pollSession = 0;
	let checking = false;
	let disposed = false;

	let state = buildState({
		current: deps.initial,
		daily: deps.initial.config.daily,
		times: configTimes(deps.initial.config),
		interserver: deps.initial.config.interserver,
		lmd: deps.initial.config.lmd,
		pickedDomain: '',
		busy: false,
		error: ''
	});

	function notify() {
		deps.onChange?.(state);
	}

	function setState(patch: Partial<ClamAVSettingsCoreState>) {
		state = buildState({
			current: patch.current ?? state.current,
			daily: patch.daily ?? state.daily,
			times: patch.times ?? state.times,
			interserver: patch.interserver ?? state.interserver,
			lmd: patch.lmd ?? state.lmd,
			pickedDomain: patch.pickedDomain ?? state.pickedDomain,
			busy: patch.busy ?? state.busy,
			error: patch.error ?? state.error
		});
	}

	function applyStatus(status: ClamAVStatus, options: { clearError: boolean }) {
		setState({
			current: status,
			daily: status.config.daily,
			times: configTimes(status.config),
			interserver: status.config.interserver,
			lmd: status.config.lmd,
			...(options.clearError ? { error: '' } : {})
		});
		notify();
	}

	function stopPolling() {
		pollSession++;
		if (intervalId !== null) {
			clearIntervalFn(intervalId);
			intervalId = null;
		}
		checking = false;
	}

	async function pollOnce(mySession: number): Promise<void> {
		if (disposed || mySession !== pollSession || checking || state.busy) return;
		checking = true;
		try {
			const status = await getStatus();
			if (disposed || mySession !== pollSession || state.busy) return;
			applyStatus(status, { clearError: true });
			syncPolling();
		} catch (err) {
			if (disposed || mySession !== pollSession) return;
			setState({ error: requestError(err) });
			notify();
		} finally {
			if (mySession === pollSession) checking = false;
		}
	}

	function syncPolling() {
		if (disposed || !state.running) {
			stopPolling();
			return;
		}
		if (intervalId !== null) return;
		const mySession = ++pollSession;
		intervalId = setIntervalFn(() => {
			void pollOnce(mySession);
		}, pollIntervalMs);
	}

	function hydrate(initial: ClamAVStatus) {
		if (initial === lastHydratedInitial) return;
		lastHydratedInitial = initial;
		applyStatus(initial, { clearError: false });
		syncPolling();
	}

	async function dispatch(action: ClamAVAction): Promise<string | null> {
		if (state.actionsDisabled) return null;
		setState({ error: '', busy: true });
		notify();
		try {
			const { job } = await (action === 'scan'
				? startScan(state.pickedDomain)
				: action === 'install'
					? startInstall()
					: startUpdate());
			await deps.navigate?.(clamAVJobHref(job));
			return job;
		} catch (err) {
			setState({ error: requestError(err) });
			return null;
		} finally {
			setState({ busy: false });
			notify();
			syncPolling();
		}
	}

	function addTime(): boolean {
		if (state.actionsDisabled || state.times.length >= maxScanTimes) return false;
		const last = state.times[state.times.length - 1] ?? { hour: 3, minute: 0 };
		setState({ times: [...state.times, { hour: (last.hour + 12) % 24, minute: last.minute }] });
		notify();
		return true;
	}

	function removeTime(index: number): boolean {
		if (state.actionsDisabled || state.times.length <= 1) return false;
		if (index < 0 || index >= state.times.length) return false;
		setState({ times: state.times.filter((_, i) => i !== index) });
		notify();
		return true;
	}

	function setTimeHour(index: number, hour: number) {
		if (index < 0 || index >= state.times.length) return;
		setState({ times: state.times.map((t, i) => (i === index ? { ...t, hour } : t)) });
		notify();
	}

	function setTimeMinute(index: number, minute: number) {
		if (index < 0 || index >= state.times.length) return;
		setState({ times: state.times.map((t, i) => (i === index ? { ...t, minute } : t)) });
		notify();
	}

	function setDaily(daily: boolean) {
		setState({ daily });
		notify();
	}

	function setInterserver(interserver: boolean) {
		setState({ interserver });
		notify();
	}

	function setLmd(lmd: boolean) {
		setState({ lmd });
		notify();
	}

	function setPickedDomain(pickedDomain: string) {
		setState({ pickedDomain });
		notify();
	}

	async function save(): Promise<boolean> {
		if (!state.changed || state.actionsDisabled || state.times.length === 0) return false;
		const primary = state.times[0];
		setState({ busy: true, error: '' });
		notify();
		try {
			const status = await saveConfig({
				daily: state.daily,
				hour: primary.hour,
				minute: primary.minute,
				times: state.times.map((t) => ({ hour: t.hour, minute: t.minute })),
				interserver: state.interserver,
				lmd: state.lmd
			});
			applyStatus(status, { clearError: true });
			return true;
		} catch (err) {
			setState({ error: requestError(err) });
			return false;
		} finally {
			setState({ busy: false });
			notify();
			syncPolling();
		}
	}

	function dispose() {
		disposed = true;
		stopPolling();
	}

	syncPolling();

	return {
		get state() {
			return state;
		},
		hydrate,
		dispatch,
		addTime,
		removeTime,
		setTimeHour,
		setTimeMinute,
		setDaily,
		setInterserver,
		setLmd,
		setPickedDomain,
		save,
		dispose
	};
}
