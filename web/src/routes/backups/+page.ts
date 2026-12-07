import { apiList } from '#lib/api/client.js';
import { PER_PAGE, type BackupJob, type BackupRun, type BackupTarget, type DbRef } from '#lib/api/backups.js';
import type { Site } from '#lib/api/sites.js';

export async function load({ fetch, url }) {
	const p = url.searchParams;
	const qs = new URLSearchParams({ page: p.get('page') ?? '1', per_page: String(PER_PAGE), sort: p.get('sort') ?? '-started_at' });
	if (p.get('status')) qs.set('filter[status]', p.get('status')!);
	if (p.get('site')) qs.set('filter[site]', p.get('site')!);
	const [jobs, runs, sites, dbs, targets] = await Promise.all([
		apiList<BackupJob>('backups/jobs?per_page=100&sort=domain', fetch),
		apiList<BackupRun>(`backups/runs?${qs}`, fetch),
		apiList<Site>('sites?per_page=100&sort=domain', fetch),
		apiList<DbRef>('databases?per_page=100&sort=name', fetch),
		apiList<BackupTarget>('backup-targets?per_page=100&sort=name', fetch)
	]);
	return { jobs: jobs.data, runs: runs.data, meta: runs.meta, sites: sites.data, databases: dbs.data.map((d) => d.name), targets: targets.data };
}
