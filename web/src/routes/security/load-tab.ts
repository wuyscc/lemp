import { loadSiteOptions, type SiteSelectionPage } from '#lib/site-selection.svelte.js';
import {
	getClamAV,
	getNFT,
	getProbePolicy,
	loadProbeMonitor,
	type ClamAVStatus,
	type NFTStatus,
	type ProbeMonitorStatus,
	type ProbePolicy
} from '#lib/api/host-security.js';
import { totpStatus } from '#lib/api/auth.js';
import type { Meta } from '#lib/api/client.js';
import {
	getFail2ban,
	getFirewall,
	listAudit,
	listBans,
	listPasskeys,
	listSessions,
	listTokens,
	PER_PAGE,
	type ApiToken,
	type AuditEntry,
	type Fail2ban,
	type Firewall,
	type IpBan,
	type Passkey,
	type SessionInfo,
	type TotpStatus
} from '#lib/api/security.js';

const orNull = <T>(p: Promise<T>) => p.catch(() => null);

// Every tab's fields are always present (empty for the tabs not shown) so the page needs no narrowing.
const none = {
	audit: [] as AuditEntry[],
	meta: { page: 1, per_page: PER_PAGE, total: 0, total_pages: 0 } as Meta,
	tokens: [] as ApiToken[],
	bans: [] as IpBan[],
	totp: { enabled: false, recovery_remaining: 0 } as TotpStatus,
	passkeys: [] as Passkey[],
	sessions: [] as SessionInfo[],
	fail2ban: null as Fail2ban | null,
	firewall: null as Firewall | null,
	nftables: null as NFTStatus | null,
	probes: null as ProbePolicy | null,
	probeMonitor: null as ProbeMonitorStatus | null,
	clamav: null as ClamAVStatus | null,
	sites: null as SiteSelectionPage | null
};

export async function loadSecurityTab(tab: 'overview' | 'fail2ban' | 'probes' | 'firewall' | 'audit' | 'tokens' | 'bans' | 'clamav', p: URLSearchParams, fetch = globalThis.fetch, isAdmin = false) {
	if (tab === 'audit') {
		const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: '-ts' });
		if (p.get('q')) qs.set('q', p.get('q')!);
		for (const k of ['user', 'method', 'status', 'from', 'to']) if (p.get(k)) qs.set(`filter[${k}]`, p.get(k)!);
		const audit = await listAudit(qs.toString(), fetch);
		return { ...none, tab, audit: audit.data, meta: audit.meta };
	}
	if (tab === 'fail2ban') {
		return { ...none, tab, fail2ban: await getFail2ban(fetch) };
	}
	if (tab === 'probes') {
		const [probes, probeMonitor] = await Promise.all([
			orNull(getProbePolicy(fetch)),
			isAdmin ? orNull(loadProbeMonitor(0, fetch)) : Promise.resolve(null)
		]);
		return { ...none, tab, probes, probeMonitor };
	}
	if (tab === 'firewall') {
		const [firewall, nftables] = await Promise.all([getFirewall(fetch), orNull(getNFT(fetch))]);
		return { ...none, tab, firewall, nftables };
	}
	if (tab === 'clamav') {
		if (!isAdmin) return { ...none, tab };
		const [clamav, sites] = await Promise.all([getClamAV(fetch), loadSiteOptions(fetch)]);
		return { ...none, tab, clamav, sites };
	}
	if (tab === 'tokens') {
		return { ...none, tab, tokens: await listTokens(fetch) };
	}
	if (tab === 'bans') {
		return { ...none, tab, bans: await listBans(fetch) };
	}
	const [totp, passkeys, sessions, fail2ban, firewall] = await Promise.all([
		totpStatus(fetch),
		listPasskeys(fetch).catch(() => [] as Passkey[]),
		listSessions(fetch),
		orNull(getFail2ban(fetch)),
		orNull(getFirewall(fetch))
	]);
	return { ...none, tab, totp, passkeys, sessions, fail2ban, firewall };
}
