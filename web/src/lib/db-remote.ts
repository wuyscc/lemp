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
	if (!fw) return `Could not check the firewall. Make sure port ${p} is only open to the hosts that need it.`;
	if (!fw.active)
		return `No active ufw or firewalld was found, so port ${p} may be reachable from the internet. Rules set directly in nftables or iptables, or a cloud provider's firewall, can still block it: check them.`;
	const name = fw.backend ?? 'The firewall';
	if (fw.port_rule) return `${name} has a rule for port ${p} (or the mysql service). Check that it only allows the hosts that need it.`;
	return `${name} is active and shows no rule for port ${p}, so other hosts are probably blocked until you allow them.`;
}

/** Turns the GET /db-server remote_access state into what the page shows. */
export function remoteAccessView(ra: RemoteAccess): RemoteAccessView {
	const notes: string[] = [];
	if (ra.setting === 'custom') {
		notes.push(`${ra.file} was edited by hand, so the panel leaves it alone. Change it on the server.`);
	}
	if (!ra.server_reachable) {
		return {
			tone: 'unknown',
			status: 'Could not ask the database server which addresses it listens on. Is it running?',
			notes,
			restrict: ra.enabled
		};
	}
	if (ra.x_plugin && ra.listening_public) {
		notes.push(`MySQL's X Protocol also listens on port ${ra.x_port || 33060}. Restricting turns it off.`);
	}
	if (!ra.listening_public) {
		return {
			tone: 'ok',
			status: `Local only: the database server accepts connections from this server only (${ra.bind_address || '127.0.0.1'}, port ${port(ra)}).`,
			notes,
			restrict: false
		};
	}
	notes.push(firewallNote(ra));
	const where = `${bindLabel(ra.bind_address)}, port ${port(ra)}`;
	if (ra.enabled) {
		return { tone: 'warn', status: `Remote access is on: the database server accepts connections from other hosts (${where}).`, notes, restrict: true };
	}
	return {
		tone: 'warn',
		status: `The database server accepts connections from other hosts (${where}), but the panel never turned Remote access on. Its default settings expose it.`,
		notes,
		restrict: ra.setting !== 'custom'
	};
}

/** The card's description, true for the state the server is in. */
export function remoteAccessIntro(ra: RemoteAccess): string {
	const p = port(ra);
	const restart = 'Changing it restarts the database server, so sites lose their database connection for a few seconds.';
	if (ra.enabled) return `Apps on other servers may connect to this database server on port ${p}. Turn it off to accept connections from this server only (127.0.0.1), which is all sites on this server need. ${restart}`;
	if (ra.server_reachable && ra.listening_public)
		return `Remote access is off in the panel, but the database server's own settings make it listen beyond this server on port ${p}. Restricting it makes it listen on 127.0.0.1 only, which is all sites on this server need. ${restart}`;
	return `Off: the database server listens on 127.0.0.1 only, which is all sites on this server need. Turn it on to let apps on other servers connect on port ${p}. ${restart}`;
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
