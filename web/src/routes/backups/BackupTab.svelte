<script lang="ts">
	import { Plus } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import BackupTargets from '#lib/components/BackupTargets.svelte';
	import JobsTab from './JobsTab.svelte';
	import RunsTab from './RunsTab.svelte';
	import type { BackupRun } from '#lib/api/backups.js';
	import type { SystemRules } from '#lib/api/rules.js';
	import type { RequestState } from '#lib/request-state.svelte.js';
	import type { loadBackupTab } from './load-tab.js';

	type Backup = Awaited<ReturnType<typeof loadBackupTab>>;

	let { backup, request, refresh, rules, ongo, params }: {
		backup: Backup;
		request: RequestState<Backup>;
		refresh: () => Promise<void>;
		params: URLSearchParams;
		rules: SystemRules;
		ongo: (changes: Record<string, string | null>) => void;
	} = $props();
	let createOpen = $state(false);

	const inProgress = (run: BackupRun | undefined | null) =>
		run?.status === 'running' || run?.restore_status === 'running' || run?.remote_status === 'running';
	let visible = $state(true);
	$effect(() => {
		const result = request.result;
		if (!result?.ok || !visible || document.hidden) return;
		const current = result.value;
		const active = current.tab === 'runs' ? current.runs.some(inProgress)
			: current.tab === 'jobs' && current.jobs.some((job) => inProgress(job.last_run));
		if (!active) return;
		const timer = setTimeout(() => {
			if (!document.hidden && request.result === result) void refresh();
		}, 3000);
		return () => clearTimeout(timer);
	});
</script>

<svelte:document onvisibilitychange={() => (visible = !document.hidden)} />

{#if backup.tab === 'jobs'}
	<Button onclick={() => (createOpen = true)} disabled={backup.sites.items.length === 0} class="mb-3"><Plus />Add job</Button>
	<JobsTab jobs={backup.jobs} sites={backup.sites} databases={backup.databases} targets={backup.targets} {rules} bind:createOpen />
{:else if backup.tab === 'runs'}
	<RunsTab runs={backup.runs} sites={backup.sites} meta={backup.meta} backupRules={rules.backup} {ongo} {params} />
{:else}
	<BackupTargets targets={backup.targets} rules={rules.backup} />
{/if}
