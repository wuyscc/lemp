import type {
	AdvisoryFinding,
	AdvisoryFindingStatus,
	AdvisoryReport,
	AdvisorySummary,
	PackageScope,
	PackageStatus
} from '#lib/api/system.js';

export const SCOPES: { value: PackageScope; label: string }[] = [
	{ value: 'lemp', label: 'LEMP packages' },
	{ value: 'system', label: 'System packages' }
];

/** "1 package", "3 packages". */
export const plural = (n: number, one: string, many = one + 's') => `${n} ${n === 1 ? one : many}`;

/** A past ISO time relative to now: "just now", "5 minutes ago", "3 hours ago", "2 days ago". */
export function relativeTime(iso: string, now = Date.now()): string {
	const then = Date.parse(iso);
	if (Number.isNaN(then)) return 'at an unknown time';
	const s = Math.max(0, Math.round((now - then) / 1000));
	if (s < 45) return 'just now';
	const m = Math.round(s / 60);
	if (m < 60) return `${plural(m, 'minute')} ago`;
	const h = Math.round(m / 60);
	if (h < 24) return `${plural(h, 'hour')} ago`;
	return `${plural(Math.round(h / 24), 'day')} ago`;
}

const noun = (scope: PackageScope) => (scope === 'lemp' ? 'LEMP package' : 'system package');

/** One sentence that states the situation for the tab's header. */
export function updatesSummary(scope: PackageScope, status: PackageStatus): string {
	if (!status.checked_at) return status.error ? 'The package check failed' : 'No package check has run yet';
	const n = status.updates.length;
	if (n === 0) return scope === 'lemp' ? 'LEMP packages are up to date' : 'Every system package is up to date';
	return `${plural(n, noun(scope))} can be upgraded`;
}

/** The CLI equivalent shown under the table. */
export const upgradeCommand = (scope: PackageScope) =>
	scope === 'lemp' ? 'sudo meow packages upgrade' : 'sudo meow packages upgrade --system';

export const upgradeLabel = (n: number) => `Upgrade ${plural(n, 'package')}`;

/** What the confirm dialog says before it starts the job. */
export function upgradeConfirm(scope: PackageScope, n: number) {
	const what = scope === 'lemp'
		? `This upgrades the ${plural(n, 'LEMP package')} listed here.`
		: `This installs the available package updates on the server: ${n} at the last check. Packages that need new dependencies or removals are held back.`;
	return {
		title: scope === 'lemp' ? 'Upgrade LEMP packages' : 'Upgrade system packages',
		command: `meow packages upgrade --yes${scope === 'system' ? ' --system' : ''}`,
		lines: [
			`${what} The list is refreshed first, so a newer release published since the check is included.`,
			'No packages are removed and your configuration files are kept.',
			scope === 'lemp'
				? 'nginx and PHP-FPM reload and the database may restart, so sites can pause for a few seconds.'
				: 'nginx, PHP-FPM, the database and other services (such as sshd or cron) may restart, so sites can pause for a few seconds. A kernel update needs a reboot to take effect.',
			'The upgrade keeps running on the server if you close this page.'
		]
	};
}

/**
 * Splits two versions at the last separator before they first differ, so the
 * changed tail can be emphasised: 1.26.1-1 vs 1.26.2-1 gives "1.26." + "1-1" / "2-1".
 */
export function versionDiff(installed: string, candidate: string) {
	let i = 0;
	while (i < installed.length && i < candidate.length && installed[i] === candidate[i]) i++;
	if (i === installed.length && i === candidate.length) return { common: installed, installed: '', candidate: '' };
	let cut = i;
	while (cut > 0 && !/[.:\-+~_]/.test(installed[cut - 1])) cut--;
	return { common: installed.slice(0, cut), installed: installed.slice(cut), candidate: candidate.slice(cut) };
}

/** The dashboard's one-line package summary and where it links. Null status: not loaded. */
export function dashboardUpdates(lemp: PackageStatus | null, system: PackageStatus | null) {
	const pending = (s: PackageStatus | null) => (s?.checked_at ? s.updates.length : 0);
	const l = pending(lemp);
	const s = pending(system);
	const href = l === 0 && s > 0 ? '/updates?tab=system' : '/updates';
	if (!lemp?.checked_at && !system?.checked_at) return { text: 'Packages have not been checked yet', pending: 0, href };
	if (l + s === 0) return { text: 'Packages are up to date', pending: 0, href };
	// The system scope lists every upgradable package, so it already holds the LEMP ones.
	const text = l > 0 && s >= l ? `${plural(s, 'package')} can be upgraded, ${l} of them LEMP`
		: l > 0 ? `${plural(l, 'LEMP package')} can be upgraded`
		: `${plural(s, 'system package')} can be upgraded`;
	return { text, pending: Math.max(l, s), href };
}

export type AdvisoryBadgeKey = 'critical' | 'high' | 'kev' | 'eol' | 'medium' | 'low';

export type AdvisorySummaryBadge = {
	key: AdvisoryBadgeKey;
	label: string;
	count: number;
};

export type AdvisoryComponentGroup = {
	component: string;
	package: string;
	installed: string;
	findings: AdvisoryFinding[];
};

const SEVERITY_RANK: Record<string, number> = {
	critical: 0,
	high: 1,
	medium: 2,
	low: 3
};

function severityRank(severity: string): number {
	return SEVERITY_RANK[severity.toLowerCase()] ?? 4;
}

/** True when the advisory report contains at least one CVE finding or EOL notice. */
export function hasAdvisories(report?: AdvisoryReport | null): boolean {
	return Boolean(report && (report.findings.length > 0 || report.eol.length > 0));
}

/** Non-zero severity / KEV / EOL counts formatted as compact summary badges. */
export function advisorySummaryBadges(summary: AdvisorySummary): AdvisorySummaryBadge[] {
	const specs: [AdvisoryBadgeKey, number, string][] = [
		['critical', summary.critical, 'Critical'],
		['high', summary.high, 'High'],
		['kev', summary.kev, 'KEV'],
		['eol', summary.eol, 'EOL'],
		['medium', summary.medium, 'Medium'],
		['low', summary.low, 'Low']
	];
	return specs
		.filter(([, count]) => count > 0)
		.map(([key, count, name]) => ({ key, count, label: `${count} ${name}` }));
}

/** Human-readable label for a finding's remediation status. */
export function advisoryStatusLabel(status: AdvisoryFindingStatus): string {
	switch (status) {
		case 'fix_available':
			return 'Fix available';
		case 'no_fix_yet':
			return 'No fix yet';
		case 'eol_branch':
			return 'EOL';
	}
}

/** Capitalises a CVE severity string for display. */
export function formatAdvisorySeverity(severity: string): string {
	const s = severity.trim();
	if (!s) return 'Unknown';
	return s.charAt(0).toUpperCase() + s.slice(1).toLowerCase();
}

const ADVISORY_COMPONENT_LABELS: Record<string, string> = {
	php: 'PHP',
	mariadb: 'MariaDB',
	mysql: 'MySQL',
	nginx: 'Nginx',
	redis: 'Redis',
	openssl: 'OpenSSL'
};

/** Human-readable display label for a core advisory component. */
export function formatAdvisoryComponent(component: string): string {
	return ADVISORY_COMPONENT_LABELS[component.toLowerCase()] ?? component;
}

/**
 * Groups CVE findings by component+package and orders both groups and findings
 * with the highest severity (and KEV) items first.
 */
export function groupAdvisoryFindings(findings: AdvisoryFinding[]): AdvisoryComponentGroup[] {
	const map = new Map<string, AdvisoryComponentGroup>();
	for (const f of findings) {
		const key = `${f.component}\0${f.package}`;
		let group = map.get(key);
		if (!group) {
			group = { component: f.component, package: f.package, installed: f.installed, findings: [] };
			map.set(key, group);
		}
		group.findings.push(f);
	}
	const groups = [...map.values()];
	for (const g of groups) {
		g.findings.sort((a, b) => {
			const sev = severityRank(a.severity) - severityRank(b.severity);
			if (sev !== 0) return sev;
			if (Boolean(a.kev) !== Boolean(b.kev)) return a.kev ? -1 : 1;
			return a.id.localeCompare(b.id);
		});
	}
	groups.sort((a, b) => {
		const sev = severityRank(a.findings[0].severity) - severityRank(b.findings[0].severity);
		if (sev !== 0) return sev;
		return a.component.localeCompare(b.component) || a.package.localeCompare(b.package);
	});
	return groups;
}
