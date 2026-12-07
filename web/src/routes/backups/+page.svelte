<script lang="ts">
	import { onMount } from 'svelte';
	import { goto, invalidateAll } from '$app/navigation';
	import { page } from '$app/state';
	import { Plus } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import BackupTargets from '#lib/components/BackupTargets.svelte';
	import JobsTab from './JobsTab.svelte';
	import RunsTab from './RunsTab.svelte';
	import type { BackupJob, BackupRun } from '#lib/api/backups.js';

	let { data } = $props();
	// svelte-ignore state_referenced_locally
	const rules = data.rules!;
	const params = $derived(page.url.searchParams);
	const tab = $derived(params.get('tab') === 'runs' ? 'runs' : params.get('tab') === 'targets' ? 'targets' : 'jobs');
	let createOpen = $state(false);

	function go(changes: Record<string, string | null>) {
		const u = new URL(page.url.href);
		for (const [k, v] of Object.entries(changes)) {
			if (v) u.searchParams.set(k, v);
			else u.searchParams.delete(k);
		}
		if (!('page' in changes)) u.searchParams.delete('page');
		goto(u);
	}
	const setTab = (v: string) => go({ tab: v === 'runs' || v === 'targets' ? v : null, status: null, site: null });

	// Poll while anything is running so the history shows the outcome.
	const active = $derived(
		data.runs.some((r: BackupRun) => r.status === 'running' || r.restore_status === 'running' || r.remote_status === 'running') ||
			data.jobs.some((j: BackupJob) => j.last_run?.status === 'running' || j.last_run?.remote_status === 'running')
	);
	onMount(() => {
		const t = setInterval(() => {
			if (active) invalidateAll();
		}, 3000);
		return () => clearInterval(t);
	});
</script>

<svelte:head><title>Backups · meow</title></svelte:head>

<PageHeader title="Backups" subtitle="Scheduled site and database archives, kept in the helper's root-only directory and optionally copied to S3 or SFTP">
	{#if tab === 'jobs'}
		<Button onclick={() => (createOpen = true)} disabled={data.sites.length === 0} class="h-9 text-[11px] tracking-[0.14em] uppercase"><Plus />Add job</Button>
	{/if}
</PageHeader>

<div class="pb-4">
	<SegTabs tabs={[{ value: 'jobs', label: `Jobs (${data.jobs.length})` }, { value: 'runs', label: `Runs (${data.meta.total})` }, { value: 'targets', label: `Targets (${data.targets.length})` }]} bind:value={() => tab, setTab} />
</div>

{#if tab === 'jobs'}
	<JobsTab jobs={data.jobs} sites={data.sites} databases={data.databases} targets={data.targets} {rules} bind:createOpen />
{:else if tab === 'runs'}
	<RunsTab runs={data.runs} sites={data.sites} meta={data.meta} backupRules={rules.backup} ongo={go} />
{:else}
	<BackupTargets targets={data.targets} rules={rules.backup} />
{/if}
