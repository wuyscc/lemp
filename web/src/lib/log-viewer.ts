import { ApiError } from '#lib/api/client.js';
import { tailLog as defaultTailLog } from '#lib/api/system.js';
import { requestError } from '#lib/errors.js';
import { MAX_BUFFER } from '#lib/format.js';

const EVENT_SOURCE_CLOSED = typeof EventSource !== 'undefined' ? EventSource.CLOSED : 2;

export type LogEventSource = {
	readonly readyState: number;
	addEventListener: (type: string, listener: (ev: Event) => void) => void;
	onerror: ((ev: Event) => void) | null;
	close: () => void;
};

export type LogStreamParams = {
	file: string;
	query: string;
	lines: number;
	follow: boolean;
};

export type LogStreamResult = {
	key: string;
	rows: string[];
};

export type LogStreamState = {
	key: string;
	params: LogStreamParams;
	result: LogStreamResult | undefined;
	rows: string[];
	loading: boolean;
	error: string;
	missing: boolean;
	live: boolean;
};

export type LogStreamChangeReason = 'tail' | 'lines';

export type LogStreamDeps = {
	tailLog?: (file: string, query: string) => Promise<{ lines: string[] }>;
	createEventSource?: (url: string) => LogEventSource;
	maxBuffer?: number;
	onChange?: (state: LogStreamState, reason?: LogStreamChangeReason) => void;
};

export function logRequestKey(params: Pick<LogStreamParams, 'file' | 'query' | 'lines'>): string {
	return JSON.stringify([params.file, params.query, params.lines]);
}

function defaultCreateEventSource(url: string): LogEventSource {
	return new EventSource(url);
}

/**
 * Headless controller for log tailing and optional SSE follow streaming.
 * Owns request keying, stale-response cancellation, tail-then-follow
 * transitions, MAX_BUFFER truncation, 404 not_found handling, and SSE events.
 */
export function createLogStreamController(deps: LogStreamDeps = {}) {
	const tailLog = deps.tailLog ?? defaultTailLog;
	const createEventSource = deps.createEventSource ?? defaultCreateEventSource;
	const maxBuffer = deps.maxBuffer ?? MAX_BUFFER;

	let sessionId = 0;
	let activeSource: LogEventSource | null = null;

	const initialParams: LogStreamParams = { file: '', query: '', lines: 200, follow: false };
	let state: LogStreamState = {
		key: logRequestKey(initialParams),
		params: initialParams,
		result: undefined,
		rows: [],
		loading: false,
		error: '',
		missing: false,
		live: false
	};

	function notify(reason?: LogStreamChangeReason) {
		deps.onChange?.(state, reason);
	}

	function setState(patch: Partial<LogStreamState>) {
		const nextKey = patch.key ?? state.key;
		const nextResult = 'result' in patch ? patch.result : state.result;
		const nextRows = nextResult?.key === nextKey ? nextResult.rows : [];
		state = {
			...state,
			...patch,
			key: nextKey,
			result: nextResult,
			rows: nextRows
		};
	}

	function closeSource() {
		activeSource?.close();
		activeSource = null;
	}

	function cancel() {
		sessionId++;
		closeSource();
	}

	async function start(params: LogStreamParams): Promise<void> {
		cancel();
		const mySession = sessionId;
		const requestedKey = logRequestKey(params);

		setState({
			key: requestedKey,
			params,
			result: params.file ? state.result : undefined,
			loading: !!params.file,
			error: '',
			missing: false,
			live: false
		});
		notify();

		if (!params.file) return;

		const current = () => mySession === sessionId && requestedKey === state.key;
		const qs = new URLSearchParams({ lines: String(params.lines) });
		if (params.query) qs.set('q', params.query);

		try {
			const r = await tailLog(params.file, qs.toString());
			if (!current()) return;

			setState({ result: { key: requestedKey, rows: r.lines } });
			notify('tail');

			if (!params.follow) return;

			const sq = params.query ? `?${new URLSearchParams({ q: params.query })}` : '';
			const stream = createEventSource(`/api/v1/logs/${encodeURIComponent(params.file)}/stream${sq}`);
			activeSource = stream;

			stream.addEventListener('ready', () => {
				if (!current()) return;
				setState({ live: true });
				notify();
			});

			stream.addEventListener('lines', (ev) => {
				if (!current()) return;
				const incoming = JSON.parse((ev as MessageEvent).data) as string[];
				const prevRows = state.result?.key === requestedKey ? state.result.rows : [];
				const nextRows = [...prevRows, ...incoming].slice(-maxBuffer);
				setState({ result: { key: requestedKey, rows: nextRows } });
				notify('lines');
			});

			stream.addEventListener('fail', () => {
				if (!current()) return;
				setState({ error: 'The log can no longer be followed.', live: false });
				stream.close();
				if (activeSource === stream) activeSource = null;
				notify();
			});

			stream.onerror = () => {
				if (!current()) return;
				const closed = stream.readyState === EVENT_SOURCE_CLOSED;
				setState({
					live: false,
					...(closed ? { error: 'Lost the connection to the log stream.' } : {})
				});
				notify();
			};
		} catch (e) {
			if (!current()) return;
			if (e instanceof ApiError && e.status === 404 && e.code === 'not_found') {
				setState({ missing: true, result: undefined });
			} else {
				setState({ error: requestError(e) });
			}
			notify();
		} finally {
			if (current()) {
				setState({ loading: false });
				notify();
			}
		}
	}

	return {
		get state() {
			return state;
		},
		start,
		cancel
	};
}
