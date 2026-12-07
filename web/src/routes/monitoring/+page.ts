import { api } from '#lib/api/client.js';
import type { Channel, MonitorSettings, MonitoringStatus } from '#lib/api/monitoring.js';

export async function load({ fetch }) {
	const [status, channels, settings] = await Promise.all([
		api<MonitoringStatus>('GET', 'monitoring/status', undefined, fetch),
		api<Channel[]>('GET', 'monitoring/channels', undefined, fetch),
		api<MonitorSettings>('GET', 'monitoring/settings', undefined, fetch)
	]);
	return { status, channels, settings };
}
