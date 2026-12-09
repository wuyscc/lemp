<script lang="ts">
	import { invalidate } from '$app/navigation';
	import { Plus } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import BackupTargets from '#lib/components/BackupTargets.svelte';
	import JobsTab from './JobsTab.svelte';
	import RunsTab from './RunsTab.svelte';
	import type { BackupRun } from '#lib/api/backups.js';
	import type { SystemRules } from '#lib/api/rules.js';
	import type { PageData } from './$types';

	let { backup, request, rules, ongo }: {
		backup: NonNullable<Awaited<PageData['request']>['value']>;
		request: PageData['request'];
		rules: SystemRules;
		ongo: (changes: Record<string, string | null>) => void;
	} = $props();
	let createOpen = $state(false);

	const inProgress = (run: BackupRun | undefined | null) =>
		run?.status === 'running' || run?.restore_status === 'running' || run?.remote_status === 'running';
	const active = $derived(backup.tab === 'runs' ? backup.runs.some(inProgress)
		: backup.tab === 'jobs' && backup.jobs.some((job) => inProgress(job.last_run)));
	let visible = $state(true);
	$effect(() => {
		if (!active || !visible || document.hidden) return;
		let stopped = false;
		let timer: ReturnType<typeof setTimeout> | undefined;
		void request.then((result) => {
			if (stopped || result.error !== null) return;
			timer = setTimeout(() => {
				if (!document.hidden) void invalidate('app:backups');
			}, 3000);
		});
		return () => {
			stopped = true;
			clearTimeout(timer);
		};
	});
</script>

<svelte:document onvisibilitychange={() => (visible = !document.hidden)} />

{#if backup.tab === 'jobs'}
	<Button onclick={() => (createOpen = true)} disabled={backup.sites.length === 0} class="mb-3"><Plus />Add job</Button>
	<JobsTab jobs={backup.jobs} sites={backup.sites} databases={backup.databases} targets={backup.targets} {rules} bind:createOpen />
{:else if backup.tab === 'runs'}
	<RunsTab runs={backup.runs} sites={backup.sites} meta={backup.meta} backupRules={rules.backup} {ongo} />
{:else}
	<BackupTargets targets={backup.targets} rules={rules.backup} />
{/if}
