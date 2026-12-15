import { getMonitoringSettings, getMonitoringStatus, listChannels } from '#lib/api/monitoring.js';
import { pageRequest } from '#lib/request-state.svelte.js';
import type { PageLoadEvent } from './$types';

export function load({ fetch }: PageLoadEvent) {
	const settings = pageRequest(getMonitoringSettings(fetch).then((settings) => ({ settings })));
	return {
		settings,
		status: pageRequest(getMonitoringStatus(fetch).then((status) => ({ status }))),
		channels: pageRequest(listChannels(fetch).then((channels) => ({ channels })))
	};
}
