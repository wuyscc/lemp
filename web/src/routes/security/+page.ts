import { api, apiList, type Meta } from '#lib/api/client.js';
import { PER_PAGE, type ApiToken, type AuditEntry, type Fail2ban, type Firewall, type SessionInfo, type TotpStatus } from '#lib/api/security.js';

const orNull = <T>(p: Promise<T>) => p.catch(() => null);

// Every tab's fields are always present (empty for the tabs not shown) so the page needs no narrowing.
const none = {
	audit: [] as AuditEntry[],
	meta: { page: 1, per_page: PER_PAGE, total: 0, total_pages: 0 } as Meta,
	tokens: [] as ApiToken[],
	totp: { enabled: false, recovery_remaining: 0 } as TotpStatus,
	sessions: [] as SessionInfo[],
	fail2ban: null as Fail2ban | null,
	firewall: null as Firewall | null
};

export async function load({ fetch, url }) {
	const p = url.searchParams;
	const tab = p.get('tab') === 'audit' ? 'audit' : p.get('tab') === 'tokens' ? 'tokens' : 'overview';
	if (tab === 'audit') {
		const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: '-ts' });
		if (p.get('q')) qs.set('q', p.get('q')!);
		for (const k of ['user', 'method', 'status', 'from', 'to']) if (p.get(k)) qs.set(`filter[${k}]`, p.get(k)!);
		const audit = await apiList<AuditEntry>(`security/audit?${qs}`, fetch);
		return { ...none, tab, audit: audit.data, meta: audit.meta };
	}
	if (tab === 'tokens') {
		return { ...none, tab, tokens: await api<ApiToken[]>('GET', 'security/tokens', undefined, fetch) };
	}
	const [totp, sessions, fail2ban, firewall] = await Promise.all([
		api<TotpStatus>('GET', 'auth/2fa', undefined, fetch),
		api<SessionInfo[]>('GET', 'security/sessions', undefined, fetch),
		orNull(api<Fail2ban>('GET', 'security/fail2ban', undefined, fetch)),
		orNull(api<Firewall>('GET', 'security/firewall', undefined, fetch))
	]);
	return { ...none, tab, totp, sessions, fail2ban, firewall };
}
