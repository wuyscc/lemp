import { orHelperError } from '#lib/api/client.js';
import { listLogs, type LogFile } from '#lib/api/system.js';

export const load = ({ fetch }) =>
	orHelperError(async () => ({ logs: await listLogs(fetch) }), { logs: [] as LogFile[] });
