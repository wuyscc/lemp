import { api, orHelperError } from '#lib/api.js';
import type { Service } from '#lib/system.js';

export const load = ({ fetch }) =>
	orHelperError(async () => ({ services: await api<Service[]>('GET', 'services', undefined, fetch) }), { services: [] as Service[] });
