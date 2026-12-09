import { pageRequest } from '#lib/page-request.js';
import type { PageLoadEvent } from './$types';
import { listBackupJobs, listBackupRuns, listBackupTargets, PER_PAGE } from '#lib/api/backups.js';
import { listDatabases } from '#lib/api/databases.js';
import { listSites } from '#lib/api/sites.js';

async function getTab(fetch: typeof globalThis.fetch, p: URLSearchParams, tab: 'jobs' | 'runs' | 'targets') {
	if (tab === 'targets') {
		const targets = await listBackupTargets('per_page=100&sort=name', fetch);
		return { tab, targets: targets.data };
	}
	if (tab === 'runs') {
		const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: p.get('sort') ?? '-started_at' });
		if (p.get('status')) qs.set('filter[status]', p.get('status')!);
		if (p.get('site')) qs.set('filter[site]', p.get('site')!);
		const [runs, sites] = await Promise.all([
			listBackupRuns(qs.toString(), fetch),
			listSites('per_page=100&sort=domain', fetch)
		]);
		return { tab, runs: runs.data, meta: runs.meta, sites: sites.data };
	}
	const [jobs, sites, dbs, targets] = await Promise.all([
		listBackupJobs('per_page=100&sort=domain', fetch),
		listSites('per_page=100&sort=domain', fetch),
		listDatabases('per_page=100&sort=name', fetch),
		listBackupTargets('per_page=100&sort=name', fetch)
	]);
	return { tab, jobs: jobs.data, sites: sites.data, databases: dbs.data.map((d) => d.name), targets: targets.data };
}

export function load({ fetch, url, depends }: PageLoadEvent) {
	depends('app:backups');
	const p = url.searchParams;
	const value = p.get('tab');
	const tab = value === 'runs' || value === 'targets' ? value : 'jobs';
	return { tab, request: pageRequest(getTab(fetch, p, tab)) };
}
