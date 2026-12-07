import { listBackupJobs, listBackupRuns, listBackupTargets, PER_PAGE } from '#lib/api/backups.js';
import { listDatabases } from '#lib/api/databases.js';
import { listSites } from '#lib/api/sites.js';

export async function load({ fetch, url }) {
	const p = url.searchParams;
	const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: p.get('sort') ?? '-started_at' });
	if (p.get('status')) qs.set('filter[status]', p.get('status')!);
	if (p.get('site')) qs.set('filter[site]', p.get('site')!);
	const [jobs, runs, sites, dbs, targets] = await Promise.all([
		listBackupJobs('per_page=100&sort=domain', fetch),
		listBackupRuns(qs.toString(), fetch),
		listSites('per_page=100&sort=domain', fetch),
		listDatabases('per_page=100&sort=name', fetch),
		listBackupTargets('per_page=100&sort=name', fetch)
	]);
	return { jobs: jobs.data, runs: runs.data, meta: runs.meta, sites: sites.data, databases: dbs.data.map((d) => d.name), targets: targets.data };
}
