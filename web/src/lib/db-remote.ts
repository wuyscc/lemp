import type { RemoteAccess } from '#lib/api/databases.js';

/** What the Databases page shows about Remote access. */
export type RemoteAccessView = {
	tone: 'ok' | 'warn' | 'unknown';
	/** One line stating the current state. */
	status: string;
	/** Extra facts (why it is exposed, the X Protocol, the firewall). */
	notes: string[];
	/** Offer "Restrict to this server only". */
	restrict: boolean;
};

const port = (ra: RemoteAccess) => ra.port || 3306;

function bindLabel(bind: string): string {
	if (bind === '' || bind === '*') return 'every interface';
	if (bind === '0.0.0.0') return 'every IPv4 interface (0.0.0.0)';
	if (bind === '::') return 'every interface (::)';
	return bind;
}

/** The firewall note for a server that listens beyond loopback. */
export function firewallNote(ra: RemoteAccess): string {
	const p = port(ra);
	const fw = ra.firewall;
	if (!fw) return `Could not inspect the firewall. Verify port ${p} is only reachable from trusted hosts.`;
	if (!fw.active)
		return `No active ufw or firewalld detected. Verify nftables, iptables, or your cloud firewall blocks port ${p} from the public internet.`;
	const name = fw.backend ?? 'The firewall';
	if (fw.port_rule) return `${name} allows port ${p} (or the mysql service). Verify it is restricted to trusted hosts.`;
	return `${name} is active with no rule for port ${p}, so external hosts are blocked unless allowed.`;
}

/** Turns the GET /db-server remote_access state into what the page shows. */
export function remoteAccessView(ra: RemoteAccess): RemoteAccessView {
	const notes: string[] = [];
	if (ra.setting === 'custom') {
		notes.push(`${ra.file} was edited by hand, so the panel leaves it alone.`);
	}
	if (!ra.server_reachable) {
		return {
			tone: 'unknown',
			status: 'Could not query the database server for its listening address. Check that it is running.',
			notes,
			restrict: ra.enabled
		};
	}
	if (ra.x_plugin && ra.listening_public) {
		notes.push(`MySQL X Protocol is also exposed on port ${ra.x_port || 33060}; restricting disables it.`);
	}
	if (!ra.listening_public) {
		return {
			tone: 'ok',
			status: `Local only: listening on ${ra.bind_address || '127.0.0.1'}, port ${port(ra)}.`,
			notes,
			restrict: false
		};
	}
	notes.push(firewallNote(ra));
	const where = `${bindLabel(ra.bind_address)}, port ${port(ra)}`;
	if (ra.enabled) {
		return { tone: 'warn', status: `Remote access is on: listening on ${where}.`, notes, restrict: true };
	}
	return {
		tone: 'warn',
		status: `Listening on ${where} via database defaults, even though remote access is off here.`,
		notes,
		restrict: ra.setting !== 'custom'
	};
}

/** The card's description, true for the state the server is in. */
export function remoteAccessIntro(ra: RemoteAccess): string {
	const p = port(ra);
	const restart = 'Changing this restarts the database server briefly.';
	if (ra.enabled) return `External apps can connect on port ${p}. Turn off to bind 127.0.0.1 only (sufficient for all sites on this server). ${restart}`;
	if (ra.server_reachable && ra.listening_public)
		return `The database server's own defaults expose port ${p} beyond localhost. Restrict it to 127.0.0.1 (sufficient for all sites on this server). ${restart}`;
	return `Bound to 127.0.0.1 only, which is all local sites need. Turn on to allow external apps on port ${p}. ${restart}`;
}

const localHosts = new Set(['localhost', '127.0.0.1', '::1']);

/** Database accounts that can only log in from another host (user@host). */
export function remoteAccounts(users: { user: string; host: string }[]): string[] {
	return users.filter((u) => !localHosts.has(u.host)).map((u) => `${u.user}@${u.host}`);
}

/** What the confirmation before restricting says about who loses access. */
export function restrictWarning(ra: RemoteAccess, accounts: string[] | null): string[] {
	const lines = [
		'The database server restarts now and then accepts connections from this server only (127.0.0.1). Sites on this server keep working after a few seconds.'
	];
	lines.push('Apps on other servers lose their connection, including MySQL Shell and MySQL Router.');
	if (ra.x_plugin) lines.push(`MySQL's X Protocol on port ${ra.x_port || 33060} is turned off.`);
	if (accounts === null) lines.push('The panel could not list the database accounts, so check for accounts with a host other than localhost yourself.');
	else if (accounts.length === 0) lines.push('No database account has a host other than localhost, so no account loses remote access.');
	else lines.push(`${accounts.length} database account${accounts.length === 1 ? '' : 's'} can only log in from another host and will stop working:`);
	return lines;
}
