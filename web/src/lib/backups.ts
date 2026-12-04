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
export const STATUS_DOT: Record<RunStatus, string> = { running: 'bg-primary', ok: 'bg-ok', failed: 'bg-destructive' };

/** Fixed error tokens from the API (helper error codes) in words. */
const ERRORS: Record<string, string> = {
	no_space: 'Not enough free disk space',
	db_failed: 'The database dump or restore failed',
	busy: 'Another backup operation was running',
	timeout: 'Timed out',
	io_error: 'Disk error',
	not_found: 'Site or archive not found',
	bad_passphrase: 'Wrong or missing passphrase',
	bad_archive: 'The archive is damaged or unsafe',
	interrupted: 'Interrupted by a panel restart',
	no_key: 'Encryption key unavailable',
	helper_unavailable: 'The privileged helper is unavailable',
	invalid_args: 'The helper rejected the request',
	auth_failed: 'The remote rejected the credentials',
	unreachable: 'The remote could not be reached',
	host_key_mismatch: "The server's host key does not match the pinned fingerprint",
	host_key_required: 'No host key is pinned for this target',
	no_permission: 'The credentials may not write to the remote location',
	tls: 'TLS certificate problem (use a trusted certificate)',
	no_bucket: 'The bucket does not exist',
	remote_failed: 'The remote storage reported an error',
	checksum: 'The remote copy did not match the archive'
};
export const errorText = (t: string) => ERRORS[t] ?? (t ? 'Failed' : '');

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
