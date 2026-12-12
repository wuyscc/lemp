import {
	Activity, Archive, Clock, CodeXml, Database, FolderOpen, Globe, LayoutDashboard,
	Network, PackageCheck, ScrollText, Server, Settings, Shield, ShieldCheck, Wrench
} from '@lucide/svelte';

export const navGroups = [
	{ items: [{ href: '/', label: 'Dashboard', icon: LayoutDashboard }] },
	{ label: 'Hosting', items: [
		{ href: '/sites', label: 'Sites', icon: Globe },
		{ href: '/certificates', label: 'Certificates', icon: ShieldCheck },
		{ href: '/databases', label: 'Databases', icon: Database },
		{ href: '/files', label: 'Files', icon: FolderOpen }
	] },
	{ label: 'Server', items: [
		{ href: '/php', label: 'PHP', icon: CodeXml },
		{ href: '/nginx', label: 'Nginx', icon: Network },
		{ href: '/services', label: 'Services', icon: Server },
		{ href: '/updates', label: 'Updates', icon: PackageCheck },
		{ href: '/logs', label: 'Logs', icon: ScrollText },
		{ href: '/settings', label: 'Settings', icon: Settings }
	] },
	{ label: 'Operations', items: [
		{ href: '/backups', label: 'Backups', icon: Archive },
		{ href: '/cron', label: 'Cron', icon: Clock },
		{ href: '/monitoring', label: 'Monitoring', icon: Activity },
		{ href: '/tools', label: 'Tools', icon: Wrench }
	] },
	{ items: [{ href: '/security', label: 'Security', icon: Shield }] }
];

export const nav = navGroups.flatMap((group) => group.items);
