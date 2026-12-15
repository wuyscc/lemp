import { pageRequest } from '#lib/request-state.svelte.js';
import type { PageLoadEvent } from './$types';
import { getSSH } from '#lib/api/host-security.js';
import { redirect } from '@sveltejs/kit';
import { getACMEEmail, getTimezone } from '#lib/api/system.js';
import { getDbLive, getDbLogging, getDbServer } from '#lib/api/databases.js';
import { remoteAccounts } from '#lib/db-remote.js';
import { requestError } from '#lib/errors.js';

import { listNginxFiles, listSnippets } from '#lib/api/nginx.js';
import { loadSiteOptions } from '#lib/site-selection.svelte.js';

async function getDatabase(fetch: typeof globalThis.fetch) {
	try {
		const info = await getDbServer(fetch);
		const [live, logging] = info.engine ? await Promise.all([
			getDbLive(fetch).catch(() => null),
			getDbLogging(fetch).catch(() => null)
		]) : [null, null];
		return { info, logging, accounts: live ? remoteAccounts(live.users) : null, error: '' };
	} catch (err) {
		return { info: null, logging: null, accounts: null, error: requestError(err) };
	}
}

async function getPage({ fetch, url }: PageLoadEvent) {
	switch (url.searchParams.get('tab')) {
		case 'ssh':
			return { tab: 'ssh' as const, ssh: await getSSH(fetch) };
		case 'nginx': {
			const [files, catalogue, sites] = await Promise.all([
				listNginxFiles(fetch), listSnippets(fetch), loadSiteOptions(fetch)
			]);
			return { tab: 'nginx' as const, files, catalogue, sites };
		}
		case 'database':
			return { tab: 'database' as const, database: await getDatabase(fetch) };
		default: {
			const [timezone, acmeEmail] = await Promise.all([
				getTimezone(fetch), getACMEEmail(fetch).catch(() => ({ email: '' }))
			]);
			return { tab: 'general' as const, timezone, acmeEmail };
		}
	}
}

export type SettingsData = Awaited<ReturnType<typeof getPage>>;
export function load(event: PageLoadEvent) {
	if (event.url.searchParams.get('tab') === 'clamav') redirect(308, '/security?tab=clamav');
	return { request: pageRequest(getPage(event)) };
}
