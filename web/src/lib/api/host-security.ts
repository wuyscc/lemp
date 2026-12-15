import { api } from './client.js';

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
	pending: PendingSecurityChange | null;
	last_change: SecurityChangeOutcome | null;
};

export type ProbePolicy = { mode: 'direct' | 'proxy'; trusted_proxies: string[] };

export type ClamAVConfig = {
	daily: boolean;
	hour: number;
	minute: number;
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

export type ClamAVReport = {
	domain: string;
	at: string;
	status: string;
	findings: string[] | null;
	error?: string;
};

export type ClamAVJob = {
	kind: 'install' | 'update' | 'scan' | 'daily';
	state: 'running' | 'completed' | 'failed' | 'interrupted';
	at?: string;
};

export type ClamAVStatus = {
	installed: boolean;
	version: string;
	config: ClamAVConfig;
	feeds: ClamAVFeed[] | null;
	reports: ClamAVReport[] | null;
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
export const startClamAVInstall = () => api<void>('POST', 'security/clamav/install');
export const startClamAVUpdate = () => api<void>('POST', 'security/clamav/update');
export const startClamAVScan = (domain: string) => api<void>('POST', 'security/clamav/scan', { domain });
