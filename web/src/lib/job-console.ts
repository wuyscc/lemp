import { getClamAVJob, type ClamAVJobStatus } from '#lib/api/host-security.js';
import {
	getToolHTTPS,
	getToolJob,
	getToolSite,
	jobSubject,
	PACKAGE_UPGRADE,
	STATE_LABEL,
	toolLabel,
	type Tool,
	type ToolHTTPS,
	type ToolJob,
	type ToolSecret,
	type ToolSite
} from '#lib/api/tools.js';
import { createJobPoller, MAX_OUTPUT, type JobPollResult } from '#lib/jobs.svelte.js';
import { createToolHTTPSWatcher } from '#lib/site-https-watcher.js';

const destinations = {
	clamav: { href: '/security?tab=clamav', label: 'ClamAV' },
	php: { href: '/php', label: 'PHP' },
	updates: { href: '/updates', label: 'Updates' },
	sites: { href: '/sites', label: 'Sites' },
	tools: { href: '/tools', label: 'Tools' }
} as const;

type Destination = keyof typeof destinations;
export type JobConsoleReference = { id: string; adapter: 'clamav' | 'tools'; fallback: Destination };

export function jobConsoleReference(id: string, source: string | null): JobConsoleReference {
	switch (source) {
		case 'clamav':
			return { id, adapter: 'clamav', fallback: 'clamav' };
		case 'php':
		case 'updates':
		case 'sites':
			return { id, adapter: 'tools', fallback: source };
		default:
			return { id, adapter: 'tools', fallback: 'tools' };
	}
}

export function fetchConsoleJob(reference: JobConsoleReference, offset: number): Promise<ClamAVJobStatus> {
	return reference.adapter === 'clamav'
		? getClamAVJob(reference.id, offset)
		: getToolJob(reference.id, offset);
}

function createsSite(tool: string | undefined) {
	return tool === 'wp_install' || tool === 'laravel_new';
}

export function followsConsoleSite(reference: JobConsoleReference, tool: string | undefined, outputExpired: boolean) {
	// Durable application setup can outlive an in-memory tools job.
	return reference.adapter === 'tools' && (createsSite(tool) || (tool === undefined && outputExpired));
}

export function describeConsoleJob(reference: JobConsoleReference, job: ToolJob | null, tools: Tool[], hasSite: boolean) {
	const tool = job?.tool;
	let destination: Destination = reference.fallback;
	if (reference.adapter === 'clamav') destination = 'clamav';
	else if (tool === PACKAGE_UPGRADE) destination = 'updates';
	else if (tool?.startsWith('php.')) destination = 'php';
	else if (createsSite(tool) || hasSite) destination = 'sites';
	else if (tool !== undefined) destination = 'tools';

	return {
		back: destinations[destination],
		title: tool ? toolLabel(tools, tool) : reference.adapter === 'clamav' ? 'ClamAV job' : 'Job output',
		upgrade: tool === PACKAGE_UPGRADE,
		scan: tool === 'security.clamav.scan'
	};
}

export type ConsoleJobStatus = Omit<ClamAVJobStatus, 'secrets'>;
export type JobConsolePresentation = ReturnType<typeof describeConsoleJob>;
export type JobConsoleSecret = { user: string; password: string; items: ToolSecret[] };

export type JobConsoleState = {
	reference: JobConsoleReference;
	job: ConsoleJobStatus | null;
	output: string;
	truncated: boolean;
	running: boolean;
	pollResult: JobPollResult<ClamAVJobStatus> | null;
	pollError: string;
	outputExpired: boolean;
	secret: JobConsoleSecret | null;
	site: ToolSite | null | undefined;
	httpsSetup: ToolHTTPS | null | undefined;
	siteWatcherError: string;
	presentation: JobConsolePresentation;
	scan: ConsoleJobStatus | null;
	followSite: boolean;
	subtitle: string | undefined;
};

export type JobConsoleDeps = {
	reference?: JobConsoleReference;
	tools?: Tool[];
	fetchJob?: (reference: JobConsoleReference, offset: number) => Promise<ClamAVJobStatus>;
	fetchSite?: (id: string) => Promise<ToolSite | null>;
	fetchHTTPS?: (id: string) => Promise<ToolHTTPS | null>;
	pollIntervalMs?: number;
	watcherPollIntervalMs?: number;
	watcherRetryIntervalMs?: number;
	watcherMaxRetries?: number;
	setTimeout?: typeof globalThis.setTimeout;
	clearTimeout?: typeof globalThis.clearTimeout;
	onChange?: (state: JobConsoleState) => void;
};

function isValidJobStatus(response: ClamAVJobStatus | null | undefined): response is ClamAVJobStatus {
	return Boolean(
		response &&
			Object.hasOwn(STATE_LABEL, response.state) &&
			typeof response.output === 'string' &&
			Number.isSafeInteger(response.next_offset)
	);
}

/**
 * Pure session controller for the job console. Coordinates incremental job
 * polling (`createJobPoller`), 404-gone `outputExpired` handoff to the durable
 * site/HTTPS watcher (`createToolHTTPSWatcher`), one-shot secret capture,
 * ClamAV scan report attachment, and derived presentation state.
 */
export function createJobConsoleController(deps: JobConsoleDeps = {}) {
	const fetchJob = deps.fetchJob ?? fetchConsoleJob;
	const fetchSite = deps.fetchSite ?? ((id: string) => getToolSite(id));
	const fetchHTTPS = deps.fetchHTTPS ?? ((id: string) => getToolHTTPS(id));

	let tools: Tool[] = deps.tools ?? [];
	let sessionId = 0;
	let activeWatcher: ReturnType<typeof createToolHTTPSWatcher> | null = null;
	let watcherSession = 0;

	let state = buildState({
		reference: deps.reference ?? { id: '', adapter: 'tools', fallback: 'tools' },
		job: null,
		output: '',
		truncated: false,
		running: false,
		pollResult: null,
		pollError: '',
		outputExpired: false,
		secret: null,
		site: undefined,
		httpsSetup: undefined,
		siteWatcherError: ''
	});

	function buildState(
		base: Omit<JobConsoleState, 'presentation' | 'scan' | 'followSite' | 'subtitle'>
	): JobConsoleState {
		const presentation = describeConsoleJob(
			base.reference,
			base.job,
			tools,
			!!base.site || !!base.httpsSetup
		);
		return {
			...base,
			presentation,
			scan: presentation.scan ? base.job : null,
			followSite: followsConsoleSite(base.reference, base.job?.tool, base.outputExpired),
			subtitle: base.job ? jobSubject(base.job.tool, base.job.domain) : undefined
		};
	}

	function notify() {
		deps.onChange?.(state);
	}

	function updateState(
		patch: Partial<Omit<JobConsoleState, 'presentation' | 'scan' | 'followSite' | 'subtitle'>>
	) {
		state = buildState({
			reference: patch.reference ?? state.reference,
			job: 'job' in patch ? patch.job! : state.job,
			output: patch.output ?? state.output,
			truncated: patch.truncated ?? state.truncated,
			running: patch.running ?? state.running,
			pollResult: 'pollResult' in patch ? patch.pollResult! : state.pollResult,
			pollError: patch.pollError ?? state.pollError,
			outputExpired: patch.outputExpired ?? state.outputExpired,
			secret: 'secret' in patch ? patch.secret! : state.secret,
			site: 'site' in patch ? patch.site : state.site,
			httpsSetup: 'httpsSetup' in patch ? patch.httpsSetup : state.httpsSetup,
			siteWatcherError: patch.siteWatcherError ?? state.siteWatcherError
		});
	}

	function stopWatcher() {
		activeWatcher?.cancel();
		activeWatcher = null;
		watcherSession = 0;
	}

	function ensureWatcher(mySession: number, id: string) {
		if (!state.followSite || mySession !== sessionId) return;
		if (activeWatcher && watcherSession === mySession) return;
		stopWatcher();
		watcherSession = mySession;
		const watcher = createToolHTTPSWatcher({
			fetchSite: () => fetchSite(id),
			fetchHTTPS: () => fetchHTTPS(id),
			pollIntervalMs: deps.watcherPollIntervalMs,
			retryIntervalMs: deps.watcherRetryIntervalMs,
			maxRetries: deps.watcherMaxRetries,
			setTimeout: deps.setTimeout,
			clearTimeout: deps.clearTimeout,
			onSite: (nextSite) => {
				if (mySession !== sessionId) return;
				updateState({ site: nextSite });
				notify();
			},
			onHTTPS: (setup) => {
				if (mySession !== sessionId) return;
				updateState({ httpsSetup: setup });
				notify();
			},
			onStateChange: (status) => {
				if (mySession !== sessionId) return;
				if (status.error !== state.siteWatcherError) {
					updateState({ siteWatcherError: status.error });
					notify();
				}
			}
		});
		activeWatcher = watcher;
		watcher.start();
	}

	const poller = createJobPoller<ClamAVJobStatus>(async (id, offset) => {
		const mySession = sessionId;
		const ref = state.reference;
		const response = await fetchJob({ ...ref, id }, offset);
		if (mySession === sessionId && isValidJobStatus(response)) {
			const { secrets: _secrets, ...status } = response;
			const nextOutput = state.output + status.output;
			updateState({
				job: status,
				output: nextOutput.slice(-MAX_OUTPUT),
				truncated: state.truncated || status.truncated || nextOutput.length > MAX_OUTPUT
			});
			ensureWatcher(mySession, id);
			notify();
		}
		return response;
	});

	function cancel() {
		sessionId++;
		poller.cancel();
		stopWatcher();
	}

	async function start(reference: JobConsoleReference): Promise<JobPollResult<ClamAVJobStatus>> {
		cancel();
		const mySession = sessionId;
		state = buildState({
			reference,
			job: null,
			output: '',
			truncated: false,
			running: true,
			pollResult: null,
			pollError: '',
			outputExpired: false,
			secret: null,
			site: undefined,
			httpsSetup: undefined,
			siteWatcherError: ''
		});
		notify();

		const result = await poller.start(
			reference.id,
			deps.pollIntervalMs === undefined ? undefined : { intervalMs: deps.pollIntervalMs }
		);
		if (mySession !== sessionId || result.kind === 'cancelled') {
			return { kind: 'cancelled' };
		}

		updateState({
			running: false,
			pollResult: result,
			pollError: result.kind === 'error' ? result.message : '',
			outputExpired: result.kind === 'gone',
			secret: poller.secrets?.length ? { user: '', password: '', items: poller.secrets } : null
		});
		ensureWatcher(mySession, reference.id);
		notify();
		return result;
	}

	function setTools(nextTools: Tool[]) {
		tools = nextTools;
		updateState({});
		notify();
	}

	function setSecret(secret: JobConsoleSecret | null) {
		updateState({ secret });
		notify();
	}

	function retrySiteWatcher() {
		if (activeWatcher && watcherSession === sessionId) {
			activeWatcher.start();
			return;
		}
		ensureWatcher(sessionId, state.reference.id);
	}

	return {
		get state() {
			return state;
		},
		start,
		cancel,
		setTools,
		setSecret,
		retrySiteWatcher
	};
}
