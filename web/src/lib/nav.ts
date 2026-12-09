export const navGroups = [
	{ items: [{ href: '/', label: 'Dashboard' }] },
	{ label: 'Hosting', items: [
		{ href: '/sites', label: 'Sites' },
		{ href: '/certificates', label: 'Certificates' },
		{ href: '/databases', label: 'Databases' },
		{ href: '/files', label: 'Files' }
	] },
	{ label: 'Server', items: [
		{ href: '/php', label: 'PHP' },
		{ href: '/nginx', label: 'Nginx' },
		{ href: '/services', label: 'Services' },
		{ href: '/logs', label: 'Logs' }
	] },
	{ label: 'Operations', items: [
		{ href: '/backups', label: 'Backups' },
		{ href: '/cron', label: 'Cron' },
		{ href: '/monitoring', label: 'Monitoring' },
		{ href: '/tools', label: 'Tools' }
	] },
	{ items: [{ href: '/security', label: 'Security' }] }
];

export const nav = navGroups.flatMap((group) => group.items);
