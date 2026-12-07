import { orHelperError } from '#lib/api/client.js';
import { getPhpInfo } from '#lib/api/sites.js';

export const load = ({ fetch }) =>
	orHelperError(() => getPhpInfo(fetch), { versions: [], ini_limits: {}, pool_limits: { pm: [], max_children: { min: 0, max: 0 } } });
