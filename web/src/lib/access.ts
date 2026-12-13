import type { Role, User } from '#lib/api/auth.js';

/**
 * What a user may do in the UI: `admin` for server settings and panel users,
 * `write` for any change. The server enforces both (internal/panel/server/routes.go
 * and auth.Role.CanWrite); the UI only hides what would be refused.
 */
export type Capability = 'admin' | 'write';

const grants: Record<Role, readonly Capability[]> = {
	admin: ['admin', 'write'],
	operator: ['write'],
	viewer: []
};

/** Whether u has capability. Users from before roles existed carry none and are admins; an unknown role has none. */
export function can(u: Pick<User, 'role'> | null | undefined, capability: Capability): boolean {
	const role = u?.role ?? 'admin';
	return Object.hasOwn(grants, role) && grants[role].includes(capability);
}
