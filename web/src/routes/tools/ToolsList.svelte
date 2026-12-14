<script lang="ts">
	import type { ColumnDef } from '@tanstack/table-core';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { invalidateAll } from '$app/navigation';
	import { Play } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import HelperUnavailable from '#lib/components/HelperUnavailable.svelte';
	import JobStateBadge from '#lib/components/JobStateBadge.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import ToolRunDialog from '#lib/components/ToolRunDialog.svelte';
	import { duration, GROUPS, jobSubject, toolLabel, type Tool, type ToolJob } from '#lib/api/tools.js';

	import type { PageData } from './$types';

	let { data }: { data: PageData & NonNullable<Awaited<PageData['request']>['value']> } = $props();
	let picked = $state<Tool | null>(null);
	const running = $derived(data.jobs.find((j) => j.state === 'running'));

	// Keep the recent-jobs table fresh while something runs.
	$effect(() => {
		if (!running) return;
		const t = setInterval(() => invalidateAll(), 3000);
		return () => clearInterval(t);
	});

</script>

<PageHeader title="Tools" subtitle="Installer commands (meow), run as background jobs" />

{#if data.error}<HelperUnavailable />{/if}

{#if running}
	<Alert.Root role="status" variant="notice" layout="bar" class="mb-4 text-sm">
		<p>{toolLabel(data.tools, running.tool)}{running.domain ? ` (${jobSubject(running.tool, running.domain)})` : ''} is running. Only one tool runs at a time.</p>
		<Button variant="outline" href="/tools/jobs/{running.id}" class="h-9 text-[11px] tracking-[0.14em] uppercase">View job</Button>
	</Alert.Root>
{/if}

<div class="grid gap-4">
	{#each GROUPS as g (g.id)}
		<Panel title={g.label}>
			<ul class="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
				{#each data.tools.filter((t) => t.group === g.id) as t (t.id)}
					<li class="flex flex-col justify-between gap-3 border bg-background p-3">
						<div>
							<h3 class="text-sm font-medium">{t.label}</h3>
							<p class="mt-1 text-xs text-muted-foreground">{t.description}</p>
						</div>
						<div>
							<Button variant="outline" size="sm" disabled={!!running} onclick={() => (picked = t)} class="text-[11px] tracking-[0.14em] uppercase"><Play />Run</Button>
						</div>
					</li>
				{/each}
			</ul>
		</Panel>
	{/each}

	<Panel title="Recent jobs" count={data.jobs.length}>
		{#if data.jobs.length === 0}
			<p class="text-sm text-muted-foreground">{data.error ? 'Jobs cannot be listed while the helper is unavailable.' : 'No jobs since the helper started. Jobs are kept in memory only.'}</p>
		{:else}
			{#snippet jobToolCell(j: ToolJob)}
				<a href="/tools/jobs/{j.id}" class="font-medium text-primary underline-offset-4 hover:underline">{toolLabel(data.tools, j.tool)}</a>
			{/snippet}
			{#snippet jobStateCell(j: ToolJob)}
				<JobStateBadge state={j.state} />
			{/snippet}
			{#snippet jobStartedCell(j: ToolJob)}
				<time datetime={j.started_at}>{new Date(j.started_at).toLocaleString()}</time>
			{/snippet}
			{@const jobColumns: ColumnDef<ToolJob, unknown>[] = [
				{ id: 'tool', header: 'Tool', cell: ({ row }) => renderSnippet(jobToolCell, row.original) },
				{ id: 'domain', header: 'Domain', meta: { cellClass: 'text-muted-foreground' }, accessorFn: (row) => jobSubject(row.tool, row.domain) ?? '' },
				{ id: 'state', header: 'State', cell: ({ row }) => renderSnippet(jobStateCell, row.original) },
				{ id: 'started', header: 'Started', meta: { cellClass: 'whitespace-nowrap text-muted-foreground' }, cell: ({ row }) => renderSnippet(jobStartedCell, row.original) },
				{ id: 'duration', header: 'Duration', meta: { cellClass: 'whitespace-nowrap text-muted-foreground' }, accessorFn: (row) => duration(row.started_at, row.finished_at) }
			]}
			<DataTable data={data.jobs} columns={jobColumns} responsive={false} getRowId={(j) => j.id} class="overflow-x-auto" />
		{/if}
	</Panel>
</div>

<ToolRunDialog bind:tool={picked} sites={data.sites} siteRules={data.rules!.site} />
