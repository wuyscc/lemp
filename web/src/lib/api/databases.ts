import { api, apiList } from './client.js';

export type Grant = { user_id: number; user: string; host: string; privileges: string };
export type Database = {
	id: number;
	name: string;
	charset: string;
	collation: string;
	grants: Grant[];
	site: { id: number; domain: string } | null;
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
	/** null: no database server, or the helper could not say. */
	remote_access?: RemoteAccess | null;
};

/** Which interfaces the database server listens on (GET /db-server). */
export type RemoteAccess = {
	/** The panel's switch: its option file says remote. */
	enabled: boolean;
	/** What the running server reports; "*" (MySQL) or "" (MariaDB) mean every interface. */
	bind_address: string;
	port: number;
	/** The server accepts TCP connections on an interface other than loopback. */
	listening_public: boolean;
	setting: 'unset' | 'local' | 'remote' | 'custom';
	/** false: the server could not be asked. */
	server_reachable: boolean;
	x_plugin: boolean;
	x_port?: number;
	file: string;
	/** null: could not be checked. */
	firewall: { active: boolean; backend?: string; port_rule: boolean } | null;
};

export type LiveDatabase = { name: string; charset: string; collation: string; registered: boolean; adoptable: boolean };
export type LiveUser = { user: string; host: string; registered: boolean; adoptable: boolean };
/** Live inventory with flags from the panel registry. */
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

export const getDbServer = (f: typeof fetch = fetch) => api<DbServer>('GET', 'db-server', undefined, f);
export const getDbLive = (f: typeof fetch = fetch) => api<DbLive>('GET', 'db-server/live', undefined, f);
export const syncDbRegistry = (f: typeof fetch = fetch) => api<DbLive>('POST', 'db-server/sync', undefined, f);
export const adoptDbObject = (
	body: { type: 'database'; name: string } | { type: 'user'; name: string; host: string },
	f: typeof fetch = fetch
) => api<void>('POST', 'db-server/adopt', body, f);

export const setRemoteAccess = (enabled: boolean, f: typeof fetch = fetch) =>
	api<RemoteAccess>('PUT', 'db-server/remote-access', { enabled }, f);

export const listDatabases = (query: string, f: typeof fetch = fetch) => apiList<Database>(`databases?${query}`, f);
export const createDatabase = (body: { name: string; charset: string; collation: string }, f: typeof fetch = fetch) =>
	api<void>('POST', 'databases', body, f);
export const deleteDatabase = (id: number, confirm: string, f: typeof fetch = fetch) =>
	api<void>('DELETE', `databases/${id}?confirm=${encodeURIComponent(confirm)}`, undefined, f);

export const listDbUsers = (query: string, f: typeof fetch = fetch) => apiList<DBUser>(`db-users?${query}`, f);
export const createDbUser = (body: unknown, f: typeof fetch = fetch) => api<DBUser>('POST', 'db-users', body, f);
export const resetDbUserPassword = (
	id: number,
	body: { generate_password: boolean } | { password: string },
	f: typeof fetch = fetch
) => api<DBUser>('POST', `db-users/${id}/password`, body, f);
export const updateDbUserGrants = (id: number, grants: unknown[], f: typeof fetch = fetch) =>
	api<void>('PUT', `db-users/${id}/grants`, { grants }, f);
export const deleteDbUser = (id: number, f: typeof fetch = fetch) => api<void>('DELETE', `db-users/${id}`, undefined, f);

export type DBLogging = {
	slow_enabled: boolean | null;
	slow_seconds: number | null;
	binlog_enabled: boolean | null;
	binlog_expiration_seconds: number | null;
	binlog_auto_purge: boolean | null;
};

export type DBLoggingUpdate = {
	slow_enabled?: boolean;
	slow_seconds?: number;
	binlog_enabled?: boolean;
	binlog_days?: number;
};

export const getDbLogging = (f: typeof fetch = fetch) => api<DBLogging>('GET', 'db-server/logging', undefined, f);
export const setDbLogging = (update: DBLoggingUpdate) => api<DBLogging>('PUT', 'db-server/logging', update);
