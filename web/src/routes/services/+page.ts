import { api, orHelperError } from '#lib/api/client.js';
import type { Service } from '#lib/api/system.js';

export const load = ({ fetch }) =>
	orHelperError(async () => ({ services: await api<Service[]>('GET', 'services', undefined, fetch) }), { services: [] as Service[] });
