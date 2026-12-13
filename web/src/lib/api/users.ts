import { api } from './client.js';
import type { Role, User } from './auth.js';

/** A panel user as GET /users lists it. */
export type ManagedUser = User & { role: Role; disabled: boolean; created_at: string };

export const ROLES: Role[] = ['admin', 'operator', 'viewer'];

export const ROLE_HELP: Record<Role, string> = {
	admin: 'Everything, including server settings and users',
	operator: 'Sites and their data, no server-wide settings',
	viewer: 'Read-only'
};

/** Users from before roles existed carry none and are admins. */
export const isAdmin = (u: Pick<User, 'role'> | null | undefined) => (u?.role ?? 'admin') === 'admin';

/** Whether removing u's admin rights (demote, disable, delete) would leave no enabled admin. */
export function isLastAdmin(u: ManagedUser, all: ManagedUser[]): boolean {
	if (u.role !== 'admin' || u.disabled) return false;
	return !all.some((o) => o.id !== u.id && o.role === 'admin' && !o.disabled);
}

export const listUsers = (f: typeof fetch = fetch) => api<ManagedUser[]>('GET', 'users', undefined, f);
export const createUser = (body: { username: string; role: Role; password?: string }, f: typeof fetch = fetch) =>
	api<ManagedUser & { password?: string }>('POST', 'users', body, f);
export const updateUser = (id: number, body: { role?: Role; disabled?: boolean }, f: typeof fetch = fetch) =>
	api<ManagedUser>('PATCH', `users/${id}`, body, f);
export const deleteUser = (id: number, f: typeof fetch = fetch) => api<void>('DELETE', `users/${id}`, undefined, f);
export const resetUserPassword = (id: number, body: { password?: string }, f: typeof fetch = fetch) =>
	api<{ password?: string }>('POST', `users/${id}/password`, body, f);
