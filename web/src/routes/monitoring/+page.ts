import { getMonitoringSettings, getMonitoringStatus, listChannels } from '#lib/api/monitoring.js';

export async function load({ fetch }) {
	const [status, channels, settings] = await Promise.all([
		getMonitoringStatus(fetch),
		listChannels(fetch),
		getMonitoringSettings(fetch)
	]);
	return { status, channels, settings };
}
