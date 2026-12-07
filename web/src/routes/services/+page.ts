import { orHelperError } from '#lib/api/client.js';
import { listServices, type Service } from '#lib/api/system.js';

export const load = ({ fetch }) =>
	orHelperError(async () => ({ services: await listServices(fetch) }), { services: [] as Service[] });
