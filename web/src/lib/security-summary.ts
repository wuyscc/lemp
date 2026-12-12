import type { Fail2ban, Firewall, FirewallBackend } from '#lib/api/security.js';

const ipv4 = /^(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(\.(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}$/;

/** A single IPv4 or IPv6 address, like the server's own check (no zone, no CIDR). */
export function isIPAddress(value: string): boolean {
	const v = value.trim();
	if (ipv4.test(v)) return true;
	if (!v.includes(':') || !/^[0-9a-fA-F:.]+$/.test(v)) return false;
	try {
		return new URL(`http://[${v}]/`).hostname !== '';
	} catch {
		return false;
	}
}

/** Returns an error message for the ban form, or '' when it is valid. */
export function banFormError(jail: string, ip: string): { jail: string; ip: string } {
	return {
		jail: jail ? '' : 'Choose a jail',
		ip: !ip.trim() ? 'Enter an IP address' : isIPAddress(ip) ? '' : 'Enter a single IPv4 or IPv6 address'
	};
}

export type TileSummary = { value: string; detail: string };

/** Banned IPs across all jails; null when fail2ban is unreadable. */
export function fail2banSummary(f: Fail2ban | null): TileSummary {
	if (!f) return { value: 'Unavailable', detail: 'Could not read fail2ban status' };
	if (!f.installed) return { value: 'Not installed', detail: 'fail2ban is not installed' };
	if (!f.running) return { value: 'Not running', detail: 'fail2ban is installed but stopped' };
	const banned = f.jails.reduce((n, j) => n + j.currently_banned, 0);
	const n = f.jails.length;
	return { value: String(banned), detail: `banned now across ${n} ${n === 1 ? 'jail' : 'jails'}` };
}

/** Active backends first, then installed, then the rest; stable by name. */
export function sortBackends(backends: FirewallBackend[]): FirewallBackend[] {
	const rank = (b: FirewallBackend) => (b.active ? 0 : b.installed ? 1 : 2);
	return [...backends].sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name));
}

export function backendStatus(b: FirewallBackend): string {
	return !b.installed ? 'Not installed' : b.active ? 'Active' : 'Inactive';
}

export function firewallSummary(f: Firewall | null): TileSummary {
	if (!f) return { value: 'Unavailable', detail: 'Could not read firewall status' };
	const active = f.backends.filter((b) => b.active);
	if (active.length === 0) return { value: 'None active', detail: 'No active firewall was detected' };
	return { value: active.map((b) => b.name).join(', '), detail: 'active' };
}

/** Jails with banned IPs first, then by name. */
export function sortJails<T extends { name: string; currently_banned: number }>(jails: T[]): T[] {
	return [...jails].sort((a, b) => b.currently_banned - a.currently_banned || a.name.localeCompare(b.name));
}
