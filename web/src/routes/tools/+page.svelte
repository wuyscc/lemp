<script lang="ts">
	import { Table } from '#lib/components/ui/table/index.js';
	import { invalidateAll } from '$app/navigation';
	import { Play } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import HelperUnavailable from '#lib/components/HelperUnavailable.svelte';
	import JobStateBadge from '#lib/components/JobStateBadge.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import ToolRunDialog from '#lib/components/ToolRunDialog.svelte';
	import { duration, GROUPS, toolLabel, type Tool } from '#lib/api/tools.js';

	let { data } = $props();
	let picked = $state<Tool | null>(null);
	const running = $derived(data.jobs.find((j) => j.state === 'running'));

	// Keep the recent-jobs table fresh while something runs.
	$effect(() => {
		if (!running) return;
		const t = setInterval(() => invalidateAll(), 3000);
		return () => clearInterval(t);
	});

	const th = 'px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase';
</script>

<svelte:head><title>Tools · meow</title></svelte:head>

<PageHeader title="Tools" subtitle="Installer commands (meow), run as background jobs" />

{#if data.error}<HelperUnavailable />{/if}

{#if running}
	<div role="status" class="mb-4 flex flex-wrap items-center justify-between gap-3 border border-primary px-3 py-2 text-sm">
		<p>{toolLabel(data.tools, running.tool)}{running.domain ? ` (${running.domain})` : ''} is running. Only one tool runs at a time.</p>
		<Button variant="outline" href="/tools/jobs/{running.id}" class="h-9 text-[11px] tracking-[0.14em] uppercase">View job</Button>
	</div>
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
			<div class="overflow-x-auto border">
				<Table class="w-full text-sm">
					<thead class="border-b">
						<tr>
							<th scope="col" class={th}>Tool</th>
							<th scope="col" class={th}>Domain</th>
							<th scope="col" class={th}>State</th>
							<th scope="col" class={th}>Started</th>
							<th scope="col" class={th}>Duration</th>
						</tr>
					</thead>
					<tbody>
						{#each data.jobs as j (j.id)}
							<tr class="border-b last:border-b-0 hover:bg-accent/50">
								<td class="px-3 py-2"><a href="/tools/jobs/{j.id}" class="font-medium text-primary underline-offset-4 hover:underline">{toolLabel(data.tools, j.tool)}</a></td>
								<td class="px-3 py-2 text-muted-foreground">{j.domain ?? ''}</td>
								<td class="px-3 py-2"><JobStateBadge state={j.state} /></td>
								<td class="px-3 py-2 whitespace-nowrap text-muted-foreground"><time datetime={j.started_at}>{new Date(j.started_at).toLocaleString()}</time></td>
								<td class="px-3 py-2 whitespace-nowrap text-muted-foreground">{duration(j.started_at, j.finished_at)}</td>
							</tr>
						{/each}
					</tbody>
				</Table>
			</div>
		{/if}
	</Panel>
</div>

<ToolRunDialog bind:tool={picked} sites={data.sites} siteRules={data.rules!.site} />
