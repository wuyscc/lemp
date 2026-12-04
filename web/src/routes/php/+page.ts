import { api, orHelperError } from '#lib/api.js';
import type { PhpInfo } from '#lib/sites.js';

export const load = ({ fetch }) =>
	orHelperError(() => api<PhpInfo>('GET', 'php', undefined, fetch), { versions: [], ini_limits: {}, pool_limits: { pm: [], max_children: { min: 0, max: 0 } } });
