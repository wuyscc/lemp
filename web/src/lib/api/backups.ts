import { api, apiList } from './client.js';

export type RunStatus = 'running' | 'ok' | 'failed';

export type BackupRun = {
	id: number;
	job_id: number | null;
	site_id: number | null;
	domain: string;
	source: 'manual' | 'schedule';
	status: RunStatus;
	archive_id: string;
	size: number;
	sha256: string;
	encrypted: boolean;
	databases: string[];
	error: string;
	started_at: string;
	finished_at: string | null;
	duration_ms: number;
	restore_status: '' | 'running' | 'ok' | 'failed';
	restore_error: string;
	restored_at: string | null;
	target_id: number | null;
	target_name: string;
	remote_status: '' | 'running' | 'ok' | 'failed';
	remote_error: string;
	local_present: boolean;
	can_restore: boolean;
	cleanup_pending: boolean;
};

export type BackupJob = {
	id: number;
	site_id: number;
	domain: string;
	schedule: string;
	keep_last: number;
	keep_days: number;
	databases: string[];
	encrypted: boolean;
	target_id: number | null;
	target_name: string;
	keep_local: boolean;
	enabled: boolean;
	next_run: string | null;
	last_run: BackupRun | null;
	created_at: string;
	updated_at: string;
	rotation_at: string | null;
	rotation_removed: number;
	rotation_error: string;
};

export type TargetType = 's3' | 'sftp';

/** Non-secret target settings as returned by the API (credentials are write-only). */
export type TargetConfig = {
	type: TargetType;
	endpoint?: string;
	region?: string;
	bucket?: string;
	prefix?: string;
	access_key?: string;
	path_style?: boolean;
	insecure?: boolean;
	host?: string;
	port?: number;
	user?: string;
	dir?: string;
	host_key?: string;
};

export type BackupTarget = {
	id: number;
	name: string;
	type: TargetType;
	config: TargetConfig;
	secret_set: boolean;
	jobs: number;
	remote_copies: number;
	created_at: string;
	updated_at: string;
};

/** Result of POST backup-targets/test; error is a fixed token. */
export type TargetTest = { ok: boolean; error: string; fingerprint: string; pinned: boolean };

export const TARGET_LABEL: Record<TargetType, string> = { s3: 'S3-compatible', sftp: 'SFTP' };

export const REMOTE_LABEL: Record<string, string> = { running: 'Uploading…', ok: 'Uploaded', failed: 'Upload failed' };

export type DbRef = { id: number; name: string };

export const PER_PAGE = 20;

export const STATUS_LABEL: Record<RunStatus, string> = { running: 'Running', ok: 'OK', failed: 'Failed' };

export const errorText = (t: string, labels: Record<string, string>) => labels[t] ?? (t ? 'Failed' : '');

export function sizeText(n: number): string {
	if (n < 1024) return `${n} B`;
	const u = ['KiB', 'MiB', 'GiB', 'TiB'];
	let v = n / 1024;
	let i = 0;
	while (v >= 1024 && i < u.length - 1) {
		v /= 1024;
		i++;
	}
	return `${v.toFixed(v < 10 ? 1 : 0)} ${u[i]}`;
}

export function durationText(ms: number): string {
	const s = Math.round(ms / 1000);
	if (s < 60) return `${s}s`;
	if (s < 3600) return `${Math.floor(s / 60)}m ${s % 60}s`;
	return `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`;
}

export const stamp = (iso: string) => iso.slice(0, 16).replace('T', ' ');

/** The latest job outcome that needs a look: a failed last run, per job. */
export const failedJobs = (jobs: BackupJob[]) =>
	jobs.filter((j) => j.last_run?.status === 'failed' || j.last_run?.remote_status === 'failed');

export const listBackupJobs = (query: string, f: typeof fetch = fetch) => apiList<BackupJob>(`backups/jobs?${query}`, f);
export const createBackupJob = (body: unknown, f: typeof fetch = fetch) => api<void>('POST', 'backups/jobs', body, f);
export const updateBackupJob = (id: number, body: unknown, f: typeof fetch = fetch) =>
	api<void>('PUT', `backups/jobs/${id}`, body, f);
export const runBackupJob = (id: number, f: typeof fetch = fetch) => api<void>('POST', `backups/jobs/${id}/run`, undefined, f);
export const deleteBackupJob = (id: number, f: typeof fetch = fetch) => api<void>('DELETE', `backups/jobs/${id}`, undefined, f);

export const listBackupRuns = (query: string, f: typeof fetch = fetch) => apiList<BackupRun>(`backups/runs?${query}`, f);
export const deleteBackupRun = (id: number, f: typeof fetch = fetch) => api<void>('DELETE', `backups/runs/${id}`, undefined, f);
export const restoreBackupRun = (id: number, body: unknown, f: typeof fetch = fetch) =>
	api<void>('POST', `backups/runs/${id}/restore`, body, f);

export const listBackupTargets = (query: string, f: typeof fetch = fetch) =>
	apiList<BackupTarget>(`backup-targets?${query}`, f);
export const createBackupTarget = (body: unknown, f: typeof fetch = fetch) => api<void>('POST', 'backup-targets', body, f);
export const updateBackupTarget = (id: number, body: unknown, f: typeof fetch = fetch) =>
	api<void>('PUT', `backup-targets/${id}`, body, f);
export const testBackupTarget = (body: unknown, f: typeof fetch = fetch) =>
	api<TargetTest>('POST', 'backup-targets/test', body, f);
export const deleteBackupTarget = (id: number, f: typeof fetch = fetch) =>
	api<void>('DELETE', `backup-targets/${id}`, undefined, f);
