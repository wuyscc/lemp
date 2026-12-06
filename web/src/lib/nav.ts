/** `more` items live in the top bar's "More" menu: pages used less often than the rest. */
export const nav = [
	{ href: '/', label: 'Dashboard' },
	{ href: '/sites', label: 'Sites' },
	{ href: '/databases', label: 'Databases' },
	{ href: '/certificates', label: 'Certificates' },
	{ href: '/php', label: 'PHP' },
	{ href: '/nginx', label: 'Nginx' },
	{ href: '/services', label: 'Services' },
	{ href: '/backups', label: 'Backups' },
	{ href: '/tools', label: 'Tools' },
	{ href: '/security', label: 'Security' },
	{ href: '/logs', label: 'Logs', more: true },
	{ href: '/cron', label: 'Cron', more: true },
	{ href: '/monitoring', label: 'Monitoring', more: true },
	{ href: '/files', label: 'Files', more: true }
] as { href: string; label: string; more?: boolean }[];

export const primaryNav = nav.filter((n) => !n.more);
export const moreNav = nav.filter((n) => n.more);
