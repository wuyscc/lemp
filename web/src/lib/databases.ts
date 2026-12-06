import { ApiError } from '#lib/api.js';
import { applyApiError } from '#lib/sites.js';

export type Grant = { user_id: number; user: string; host: string; privileges: string };
export type Database = {
	id: number;
	name: string;
	charset: string;
	collation: string;
	grants: Grant[];
	created_at: string;
};
export type UserGrant = { database_id: number; database: string; privileges: string };
export type DBUser = {
	id: number;
	name: string;
	host: string;
	grants: UserGrant[];
	/** Present only in the response that generated it. */
	password?: string;
	created_at: string;
	updated_at: string;
};
export type DbServer = {
	engine: string;
	charsets: Record<string, string[]>;
	hosts: string[];
	privileges: string[];
	/** Privileges allowed in a custom grant list. */
	privilege_list: string[];
	reserved_names: string[];
	reserved_db_prefix: string;
	password: { min: number; max: number };
	/** Regex source a database or user name must match. */
	name_pattern: string;
	/** Regex source a password must match. */
	password_pattern: string;
};

export type LiveDatabase = { name: string; charset: string; collation: string; registered: boolean; adoptable: boolean };
export type LiveUser = { user: string; host: string; registered: boolean; adoptable: boolean };
/** What is really on the database server (GET /db-server/live). */
export type DbLive = {
	databases: LiveDatabase[];
	users: LiveUser[];
	grants: { database: string; user: string; host: string; privileges: string[] }[];
};

export const PER_PAGE = 20;
export const PRIV_LABEL: Record<string, string> = {
	read_only: 'Read only',
	read_write: 'Read and write',
	all: 'All on this database'
};

/** `presets` and the allowed list come from GET /db-server. A grant is a preset name or a comma separated list of allowed privileges ("SELECT, INSERT"). */
export const isPreset = (p: string, presets: string[]) => presets.includes(p);
export const privLabel = (p: string) => PRIV_LABEL[p] ?? p;
export const parsePrivList = (p: string, presets: string[]) => (p && !isPreset(p, presets) ? p.split(',').map((x) => x.trim()).filter(Boolean) : []);
/** Canonical order, as the server stores it. */
export const joinPrivList = (picked: string[], all: string[]) => all.filter((x) => picked.includes(x)).join(', ');

export const NETWORK_ERROR = 'Request failed. Check your connection and try again.';

/** Message for a failed request in a dialog; non-API failures (network) get a generic text. */
export const requestError = (e: unknown) => (e instanceof ApiError ? e.message : NETWORK_ERROR);

/** Like applyApiError, but also lists messages of field errors that have no input in the form. */
export function dbFormError(form: Parameters<typeof applyApiError>[0], e: unknown): string {
	if (!(e instanceof ApiError)) return NETWORK_ERROR;
	const msg = applyApiError(form, e);
	if (!msg || e.fields.length === 0) return msg;
	return `${e.message}: ${e.fields.map((f) => `${f.field} ${f.message}`).join('; ')}`;
}
