import { api } from './client.js';
import type { ToolJobStatus } from './tools.js';

export type PendingSecurityChange = {
	id: string;
	kind: 'ssh' | 'nftables';
	deadline: string;
	ports?: number[] | null;
};

export type SecurityChangeOutcome = { state: 'applied' | 'reverted'; at: string };

export type SSHSettings = {
	port: number;
	password: boolean;
	interactive: boolean;
	root_login: 'no' | 'prohibit-password' | 'yes' | 'forced-commands-only';
	max_tries: number;
	grace: number;
};

export type SSHStatus = SSHSettings & {
	installed: boolean;
	available: boolean;
	ports: number[] | null;
	public_key: boolean;
	service: string;
	socket: boolean;
	editable: boolean;
	pending: PendingSecurityChange | null;
	last_change: SecurityChangeOutcome | null;
};

export type NFTStatus = {
	installed: boolean;
	managed: boolean;
	blocked: boolean;
	ports: number[] | null;
	ssh_ports: number[] | null;
	rules?: string;
	pending: PendingSecurityChange | null;
	last_change: SecurityChangeOutcome | null;
};

export type ProbePolicy = {
	mode: 'direct' | 'proxy';
	trusted_proxies: string[];
	extended_signatures?: boolean;
	extended_available?: boolean;
};

export type ClamAVScanTime = {
	hour: number;
	minute: number;
};

export type ClamAVConfig = {
	daily: boolean;
	hour: number;
	minute: number;
	times?: ClamAVScanTime[];
	interserver: boolean;
	lmd: boolean;
};

export type ClamAVFeed = {
	id: 'talos' | 'interserver' | 'lmd';
	enabled: boolean;
	updated_at?: string | null;
	checked_at?: string | null;
	signed: boolean;
	status: string;
	error?: string;
};

export type ClamAVReportSummary = {
	id: string;
	job?: string;
	domain: string;
	at: string;
	status: string;
	finding_count: number;
	error?: string;
};

export type ClamAVFindingPage = {
	findings: string[];
	next_offset?: number;
};

export type ClamAVJobStatus = ToolJobStatus & {
	reports?: ClamAVReportSummary[];
};

export type ClamAVJob = {
	id?: string;
	kind: 'install' | 'update' | 'scan' | 'daily';
	state: 'running' | 'completed' | 'failed' | 'interrupted';
	at?: string;
};

export type ClamAVStatus = {
	installed: boolean;
	version: string;
	config: ClamAVConfig;
	feeds: ClamAVFeed[] | null;
	reports: ClamAVReportSummary[] | null;
	jobs: ClamAVJob[];
	scan_running: boolean;
	update_running: boolean;
	install_running: boolean;
};

export const getSSH = (f: typeof fetch = fetch) => api<SSHStatus>('GET', 'security/ssh', undefined, f);
export const stageSSH = (body: SSHSettings) => api<PendingSecurityChange>('PUT', 'security/ssh', body);
export const getNFT = (f: typeof fetch = fetch) => api<NFTStatus>('GET', 'security/nftables', undefined, f);
export const stageNFT = (ports: number[]) => api<PendingSecurityChange>('PUT', 'security/nftables', { ports });
export const finishSecurityChange = (id: string, decision: 'confirm' | 'cancel') =>
	api<void>('POST', 'security/change/finish', { id, decision });
export const getProbePolicy = (f: typeof fetch = fetch) => api<ProbePolicy>('GET', 'security/probes', undefined, f);
export const setProbePolicy = (body: ProbePolicy) => api<ProbePolicy>('PUT', 'security/probes', body);
export const getClamAV = (f: typeof fetch = fetch) => api<ClamAVStatus>('GET', 'security/clamav', undefined, f);
export const setClamAV = (body: ClamAVConfig) => api<ClamAVStatus>('PUT', 'security/clamav', body);
export const startClamAVInstall = () => api<{ job: string }>('POST', 'security/clamav/install');
export const startClamAVUpdate = () => api<{ job: string }>('POST', 'security/clamav/update');
export const startClamAVScan = (domain: string) => api<{ job: string }>('POST', 'security/clamav/scan', { domain });
export const clamAVJobHref = (id: string) => `/tools/jobs/${id}?source=clamav`;
export const getClamAVJob = (id: string, offset: number, f: typeof fetch = fetch) =>
	api<ClamAVJobStatus>('GET', `security/clamav/jobs/${id}?offset=${offset}`, undefined, f);
export const getClamAVReportFindings = (id: string, offset: number, f: typeof fetch = fetch) =>
	api<ClamAVFindingPage>('GET', `security/clamav/reports/${encodeURIComponent(id)}?offset=${offset}`, undefined, f);

export type ProbeMonitorConfig = {
	mode: 'off' | 'report' | 'active';
	reputation: boolean;
	allow: string[];
};
export type ProbeFinding = {
	id: string;
	site: string;
	address: string;
	rule: string;
	count: number;
	last_seen: string;
	possible_exposure: boolean;
	dismissed: boolean;
	sources?: string[];
};
export type ProbeMonitorStatus = {
	config: ProbeMonitorConfig;
	proxy: boolean;
	findings: ProbeFinding[];
	blocks: { address: string; until: string }[];
	uncovered: string[];
	feeds: { name: string; updated: string | null | undefined; error?: string }[];
	last_run: string | null;
	error: string;
	more: boolean;
};
export const loadProbeMonitor = (offset = 0, f: typeof fetch = fetch) =>
	api<ProbeMonitorStatus>('GET', `security/probes/findings?offset=${offset}`, undefined, f);
export const configureProbeMonitor = (config: ProbeMonitorConfig) =>
	api<ProbeMonitorStatus>('PUT', 'security/probes/monitor', config);
export const handleProbeFinding = (id: string, action: 'block' | 'unblock' | 'dismiss') =>
	api<ProbeMonitorStatus>('POST', 'security/probes/action', { id, action });
