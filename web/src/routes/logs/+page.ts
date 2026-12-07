import { api, orHelperError } from '#lib/api/client.js';
import type { LogFile } from '#lib/api/system.js';

export const load = ({ fetch }) =>
	orHelperError(async () => ({ logs: await api<LogFile[]>('GET', 'logs', undefined, fetch) }), { logs: [] as LogFile[] });
