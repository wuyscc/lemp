import { api } from './client.js';

export type Bounds = { min: number; max: number };

export type IniLimit = { min: number; max: number; unit?: string };

export type SiteRules = {
	max_domain_len: number;
	domain_pattern: string;
	root_pattern: string;
	url_path_pattern: string;
	url_pattern: string;
	auth_user_pattern: string;
	max_redirects: number;
	monitor_path_pattern: string;
	auth_password: Bounds;
};

export type PHPRules = {
	pms: string[];
	children: Bounds;
	ini_limits: Record<string, IniLimit>;
};

export type TargetPatterns = {
	endpoint: string;
	host: string;
	bucket: string;
	region: string;
	prefix: string;
	user: string;
	finger: string;
	dir_seg: string;
};

export type BackupRules = {
	passphrase: Bounds;
	max_cred_len: number;
	max_private_key: number;
	pem_key_start: string;
	target: TargetPatterns;
	error_labels: Record<string, string>;
	keep_last: Bounds;
	keep_days: Bounds;
	max_databases: number;
};

export type CronRules = {
	max_entries: number;
	specials: string[];
	ranges: [number, number][];
	field_pattern: string;
	script_pattern: string;
};

export type SystemRules = {
	site: SiteRules;
	php: PHPRules;
	backup: BackupRules;
	cron: CronRules;
};

export const getRules = (f: typeof fetch = fetch) => api<SystemRules>('GET', 'system/rules', undefined, f);
