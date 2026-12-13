import { api, apiList } from './client.js';

export type TotpStatus = { enabled: boolean; recovery_remaining: number };

export type Passkey = { id: number; name: string; created_at: string; last_used_at: string | null };
export type PasskeyChallenge = { options: unknown; challenge_token: string };

export type SessionInfo = { id: number; created_at: string; expires_at: string; ip: string; current: boolean };

export type ApiToken = {
	id: number;
	name: string;
	prefix: string;
	scope: 'read' | 'write';
	created_at: string;
	last_used_at: string | null;
	expires_at: string | null;
	revoked: boolean;
	expired: boolean;
};
/** Returned once by POST security/tokens; `token` is never available again. */
export type CreatedToken = ApiToken & { token: string };

export type AuditEntry = {
	id: number;
	ts: string;
	user_id: number | null;
	username: string;
	token_id: number | null;
	method: 'POST' | 'PUT' | 'PATCH' | 'DELETE';
	path: string;
	status: number;
	ip: string;
	request_id: string;
	action: string;
	detail: string;
};

export type Jail = {
	name: string;
	currently_failed: number;
	total_failed: number;
	currently_banned: number;
	total_banned: number;
	banned_ips: string[];
	ips_truncated: boolean;
};
export type Fail2ban = { installed: boolean; running: boolean; jails: Jail[]; truncated: boolean };

export type FirewallBackend = {
	name: 'ufw' | 'firewalld' | 'nftables';
	installed: boolean;
	active: boolean;
	ports: string[];
	services: string[];
	rules: number;
	truncated: boolean;
};
export type Firewall = { backends: FirewallBackend[] };

/** An active panel login ban (too many failed logins from one IP). */
export type IpBan = { ip: string; until: string; reason: string; created_at: string; strikes: number };

export const PER_PAGE = 20;

export const SCOPE_LABEL: Record<ApiToken['scope'], string> = { read: 'Read only', write: 'Read and write' };
export const EXPIRY_CHOICES: [number, string][] = [
	[0, 'Never'],
	[7, '7 days'],
	[30, '30 days'],
	[90, '90 days'],
	[365, '1 year']
];

export function tokenState(t: ApiToken): 'revoked' | 'expired' | 'active' {
	return t.revoked ? 'revoked' : t.expired ? 'expired' : 'active';
}

/** Copies text; resolves false when the clipboard is unavailable. */
export async function copyText(text: string): Promise<boolean> {
	try {
		await navigator.clipboard.writeText(text);
		return true;
	} catch {
		return false;
	}
}

export const listAudit = (query: string, f: typeof fetch = fetch) => apiList<AuditEntry>(`security/audit?${query}`, f);
export const listTokens = (f: typeof fetch = fetch) => api<ApiToken[]>('GET', 'security/tokens', undefined, f);
export const createToken = (body: unknown, f: typeof fetch = fetch) => api<CreatedToken>('POST', 'security/tokens', body, f);
export const revokeToken = (id: number, f: typeof fetch = fetch) => api<void>('DELETE', `security/tokens/${id}`, undefined, f);
export const listSessions = (f: typeof fetch = fetch) => api<SessionInfo[]>('GET', 'security/sessions', undefined, f);
export const revokeSession = (id: number, f: typeof fetch = fetch) => api<void>('DELETE', `security/sessions/${id}`, undefined, f);
export const listBans = (f: typeof fetch = fetch) => api<IpBan[]>('GET', 'security/bans', undefined, f);
export const unbanIp = (ip: string, f: typeof fetch = fetch) =>
	api<void>('DELETE', `security/bans/${encodeURIComponent(ip)}`, undefined, f);
export const getFail2ban = (f: typeof fetch = fetch) => api<Fail2ban>('GET', 'security/fail2ban', undefined, f);
export const getFirewall = (f: typeof fetch = fetch) => api<Firewall>('GET', 'security/firewall', undefined, f);

export const listPasskeys = (f: typeof fetch = fetch) => api<Passkey[]>('GET', 'auth/passkeys', undefined, f);
export const beginPasskeyRegister = (f: typeof fetch = fetch) =>
	api<PasskeyChallenge>('POST', 'auth/passkeys/register/begin', undefined, f);
export const finishPasskeyRegister = (
	body: { challenge_token: string; name: string; credential: unknown },
	f: typeof fetch = fetch
) => api<Passkey>('POST', 'auth/passkeys/register/finish', body, f);
export const deletePasskey = (id: number, f: typeof fetch = fetch) => api<void>('DELETE', `auth/passkeys/${id}`, undefined, f);

export const changeFail2ban = (action: 'ban' | 'unban', jail: string, ip: string) =>
	api<void>('POST', `security/fail2ban/${action}`, { jail, ip });
