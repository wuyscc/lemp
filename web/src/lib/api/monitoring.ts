import { api } from './client.js';

export type CheckStatus = 'ok' | 'failing' | 'unknown';
export type CheckKind = 'helper' | 'service' | 'disk' | 'cert' | 'site';

export type Check = {
	key: string;
	kind: CheckKind;
	name: string;
	status: CheckStatus;
	since: string;
	last_checked: string;
	error: string;
};

export type Incident = { id: number; key: string; message: string; opened_at: string; closed_at: string | null };

export type MonitoringStatus = {
	enabled: boolean;
	last_run: string | null;
	channels: number;
	checks: Check[];
	open_incidents: Incident[];
	recent_incidents: Incident[];
};

export type MonitorSettings = {
	enabled: boolean;
	interval_seconds: number;
	failures: number;
	disk_percent: number;
	cert_days: number;
	cooldown_minutes: number;
};

export type ChannelType = 'email' | 'telegram' | 'webhook';

export type Channel = {
	id: number;
	name: string;
	type: ChannelType;
	enabled: boolean;
	config: {
		host?: string;
		port?: number;
		security?: 'starttls' | 'tls';
		username?: string;
		from?: string;
		to?: string;
		chat_id?: string;
		allow_insecure?: boolean;
	};
	secrets_set: Partial<Record<'password' | 'bot_token' | 'url' | 'signing_secret', boolean>>;
	created_at: string;
	updated_at: string;
};

export type ChannelTest = { ok: boolean; error: string };

export const CHANNEL_LABEL: Record<ChannelType, string> = { email: 'Email (SMTP)', telegram: 'Telegram', webhook: 'Webhook' };

export const KIND_LABEL: Record<CheckKind, string> = { helper: 'Helper', service: 'Service', disk: 'Disk', cert: 'Certificate', site: 'Site' };

export const STATUS_LABEL: Record<CheckStatus, string> = { ok: 'OK', failing: 'Failing', unknown: 'Unknown' };

const ERROR_TEXT: Record<string, string> = {
	unreachable: 'Helper unreachable',
	inactive: 'Not running',
	failed: 'Failed',
	high_usage: 'Usage above threshold',
	expiring: 'Expiring soon',
	expired: 'Expired',
	timeout: 'Timed out',
	tls_error: 'TLS error',
	connect_failed: 'Connection failed',
	status_5xx: 'Server error (5xx)',
	too_many_redirects: 'Too many redirects',
	bad_request: 'Bad request',
	blocked: 'Blocked by another firewall',
	feed_failed: 'Signature update failed'
};
const TEST_ERROR_TEXT: Record<string, string> = {
	connect_failed: 'Could not connect to the server.',
	tls_failed: 'TLS failed: the server certificate could not be verified or STARTTLS is missing.',
	auth_failed: 'The server rejected the login.',
	smtp_failed: 'The mail server rejected the message.',
	request_failed: 'The request failed (no response).',
	http_3xx: 'The endpoint answered with a redirect, which is not followed.',
	http_4xx: 'The endpoint rejected the request (4xx).',
	http_5xx: 'The endpoint failed (5xx).',
	bad_url: 'The URL is not allowed.',
	bad_token: 'The bot token is not valid.',
	no_key: 'Secrets cannot be read: no key file is configured.',
	secret_unreadable: 'The stored secrets cannot be read. Save the channel again.'
};

export const errorText = (token: string) => (token ? (ERROR_TEXT[token] ?? token) : '');
export const testErrorText = (token: string) => TEST_ERROR_TEXT[token] ?? `Failed (${token}).`;

export const stamp = (iso: string) => iso.slice(0, 16).replace('T', ' ');

/** "3 min", "2 h", "5 d": how long ago iso was, coarse on purpose. */
export function ago(iso: string, now = Date.now()): string {
	const s = Math.max(0, Math.round((now - new Date(iso).getTime()) / 1000));
	if (s < 90) return `${s} s`;
	if (s < 5400) return `${Math.round(s / 60)} min`;
	if (s < 129600) return `${Math.round(s / 3600)} h`;
	return `${Math.round(s / 86400)} d`;
}

export function duration(from: string, to: string): string {
	return ago(from, new Date(to).getTime());
}

export const getMonitoringStatus = (f: typeof fetch = fetch) => api<MonitoringStatus>('GET', 'monitoring/status', undefined, f);
export const listChannels = (f: typeof fetch = fetch) => api<Channel[]>('GET', 'monitoring/channels', undefined, f);
export const createChannel = (body: unknown, f: typeof fetch = fetch) => api<void>('POST', 'monitoring/channels', body, f);
export const updateChannel = (id: number, body: unknown, f: typeof fetch = fetch) =>
	api<void>('PUT', `monitoring/channels/${id}`, body, f);
export const testChannel = (id: number, f: typeof fetch = fetch) =>
	api<ChannelTest>('POST', `monitoring/channels/${id}/test`, undefined, f);
export const deleteChannel = (id: number, f: typeof fetch = fetch) =>
	api<void>('DELETE', `monitoring/channels/${id}`, undefined, f);
export const getMonitoringSettings = (f: typeof fetch = fetch) =>
	api<MonitorSettings>('GET', 'monitoring/settings', undefined, f);
export const updateMonitoringSettings = (body: MonitorSettings, f: typeof fetch = fetch) =>
	api<void>('PUT', 'monitoring/settings', body, f);
