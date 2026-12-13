import {
	Activity, Archive, Clock, CodeXml, Database, FolderOpen, Globe, LayoutDashboard,
	Network, PackageCheck, ScrollText, Server, Settings, Shield, ShieldCheck, Users, Wrench
} from '@lucide/svelte';
import type { Role } from '#lib/api/auth.js';

export type NavItem = { href: string; label: string; icon: typeof Shield; adminOnly?: boolean };
export type NavGroup = { label?: string; items: NavItem[] };

export const navGroups: NavGroup[] = [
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
	{ items: [
		{ href: '/security', label: 'Security', icon: Shield },
		{ href: '/users', label: 'Users', icon: Users, adminOnly: true }
	] }
];

/** The navigation a user with role sees; users from before roles have none and are admins. */
export function navFor(role: Role | undefined): NavGroup[] {
	const admin = (role ?? 'admin') === 'admin';
	return navGroups
		.map((group) => ({ ...group, items: group.items.filter((item) => admin || !item.adminOnly) }))
		.filter((group) => group.items.length > 0);
}

export const nav = navGroups.flatMap((group) => group.items);
