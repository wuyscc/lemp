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
	if (!fw.active) return `No ufw or firewalld is active, so anyone who can reach this server can reach port ${p}.`;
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
