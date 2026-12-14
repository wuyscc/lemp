<script lang="ts">
	import type { ColumnDef } from '@tanstack/table-core';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { Activity, Bell, Clock } from '@lucide/svelte';
	import Panel from '#lib/components/Panel.svelte';
	import StatCard from '#lib/components/StatCard.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import HelperUnavailable from '#lib/components/HelperUnavailable.svelte';
	import { KIND_LABEL, STATUS_LABEL, ago, duration, errorText, stamp, type MonitoringStatus } from '#lib/api/monitoring.js';
	import { MONITOR_STATUS_DOT } from '#lib/status.js';

	let { status: st, interval }: { status: MonitoringStatus; interval?: number } = $props();

	const failing = $derived(st.checks.filter((c) => c.status === 'failing').length);
	const helperDown = $derived(st.checks.some((c) => c.kind === 'helper' && c.status === 'failing'));
	const nameOf = (key: string) => st.checks.find((c) => c.key === key)?.name ?? key.split(':').slice(1).join(':');

	type MonitorCheck = MonitoringStatus['checks'][number];

</script>

{#if helperDown}
	<div class="mb-6"><HelperUnavailable /></div>
{/if}
<div class="grid gap-px border bg-border sm:grid-cols-3">
	<StatCard label="Failing checks" icon={Activity} value={failing} caption={`${st.checks.length} checks in total`} />
	<StatCard label="Open incidents" icon={Bell} value={st.open_incidents.length} caption={st.channels === 0 ? 'No channel enabled: nobody is notified' : `${st.channels} ${st.channels === 1 ? 'channel' : 'channels'} enabled`} />
	<StatCard label="Last check" icon={Clock} value={st.last_run ? ago(st.last_run) : 'No checks yet'} unit={st.last_run ? 'ago' : undefined} caption={st.enabled ? (interval ? `Every ${interval} s` : undefined) : 'Monitoring is turned off'} />
</div>

<div class="mt-6 grid gap-6">
	<Panel title="Checks" count={st.checks.length}>
		{#if st.checks.length === 0}
			<p class="text-xs text-muted-foreground">{st.enabled ? 'No check has run yet.' : 'Monitoring is turned off in Settings.'}</p>
		{:else}
			{#snippet checkNameCell(c: MonitorCheck)}
				{c.name} <span class="ml-1 align-middle"><Chip>{KIND_LABEL[c.kind]}</Chip></span>
			{/snippet}
			{#snippet checkStatusCell(c: MonitorCheck)}
				<span class="inline-flex items-center gap-1.5 text-xs"><span class="size-1.5 {MONITOR_STATUS_DOT[c.status]}" aria-hidden="true"></span>{STATUS_LABEL[c.status]}</span>
			{/snippet}
			{#snippet checkDetailCell(c: MonitorCheck)}
				<span class="text-xs {c.status === 'failing' ? 'text-destructive' : 'text-muted-foreground'}">{c.status === 'unknown' ? 'Cannot be determined right now' : errorText(c.error) || '—'}</span>
			{/snippet}
			{@const checkColumns: ColumnDef<MonitorCheck, unknown>[] = [
				{ id: 'check', header: 'Check', meta: { cellClass: 'font-medium' }, cell: ({ row }) => renderSnippet(checkNameCell, row.original) },
				{ id: 'status', header: 'Status', cell: ({ row }) => renderSnippet(checkStatusCell, row.original) },
				{ id: 'detail', header: 'Detail', cell: ({ row }) => renderSnippet(checkDetailCell, row.original) },
				{ id: 'since', header: 'Since', meta: { cellClass: 'text-xs tabular-nums' }, accessorFn: (row) => stamp(row.since) },
				{ id: 'last_checked', header: 'Last checked', meta: { cellClass: 'text-xs tabular-nums text-muted-foreground' }, accessorFn: (row) => `${ago(row.last_checked)} ago` }
			]}
			<DataTable data={st.checks} columns={checkColumns} bordered={false} getRowId={(c) => c.key} rowClass={() => 'max-md:py-2'} />
		{/if}
	</Panel>

	<Panel title="Open incidents" count={st.open_incidents.length}>
		{#if st.open_incidents.length === 0}
			<p class="text-xs text-muted-foreground">No open incidents.</p>
		{:else}
			<ul class="grid gap-2 text-sm">
				{#each st.open_incidents as i (i.id)}
					<li class="flex flex-wrap items-center justify-between gap-x-3 gap-y-0.5">
						<span class="flex min-w-0 items-center gap-2"><span class="size-1.5 shrink-0 bg-destructive" aria-hidden="true"></span><span class="break-words">{i.message}</span></span>
						<span class="shrink-0 text-xs text-muted-foreground tabular-nums">since {stamp(i.opened_at)}</span>
					</li>
				{/each}
			</ul>
		{/if}
	</Panel>

	<Panel title="History" count={st.recent_incidents.length ? `last ${st.recent_incidents.length}` : undefined}>
		{#if st.recent_incidents.length === 0}
			<p class="text-xs text-muted-foreground">No closed incidents yet.</p>
		{:else}
			<ul class="grid gap-2 text-sm">
				{#each st.recent_incidents as i (i.id)}
					<li class="flex flex-wrap items-center justify-between gap-x-3 gap-y-0.5">
						<span class="min-w-0 break-words">{i.message} <span class="text-xs text-muted-foreground">({nameOf(i.key)})</span></span>
						<span class="shrink-0 text-xs text-muted-foreground tabular-nums">{stamp(i.opened_at)} · {duration(i.opened_at, i.closed_at ?? i.opened_at)}</span>
					</li>
				{/each}
			</ul>
		{/if}
	</Panel>
</div>
