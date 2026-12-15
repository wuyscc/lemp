<script lang="ts">
	import type { ColumnDef } from '@tanstack/table-core';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import Pager from '#lib/components/Pager.svelte';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { Filter, X } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Chip from '#lib/components/Chip.svelte';
	import PageRequest from '#lib/components/PageRequest.svelte';
	import type { TabRequest } from '#lib/request-state.svelte.js';
	import type { loadSecurityTab } from './load-tab.js';
	import { stamp } from '#lib/api/backups.js';
	import { auditStatusDot } from '#lib/status.js';
	import type { AuditEntry } from '#lib/api/security.js';

	let {
		source, params,
		ongo
	}: {
		source: TabRequest<Awaited<ReturnType<typeof loadSecurityTab>>>;
		params: URLSearchParams;
		ongo: (changes: Record<string, string | null>) => void;
	} = $props();

	const fields = ['q', 'user', 'method', 'status', 'from', 'to'] as const;
	const filtered = $derived(fields.some((key) => params.has(key)));
	let { q, user, method, status, from, to } = $derived({
		q: params.get('q') ?? '',
		user: params.get('user') ?? '',
		method: params.get('method') ?? '',
		status: params.get('status') ?? '',
		from: params.get('from') ?? '',
		to: params.get('to') ?? ''
	});
	function apply(e: SubmitEvent) {
		e.preventDefault();
		const draft = { q, user, method, status, from, to };
		ongo(Object.fromEntries(fields.map((key) => [key, draft[key].trim() || null])));
	}
	function clear() {
		ongo(Object.fromEntries(fields.map((key) => [key, null])));
	}
</script>

<form onsubmit={apply} role="search" aria-label="Filter audit log" class="mb-4 flex flex-wrap items-end gap-3 border bg-card p-3">
	<div class="grid gap-1.5">
		<label for="f-q" class="text-xs font-medium text-muted-foreground">Path contains</label>
		<Input id="f-q" bind:value={q} class="w-44" />
	</div>
	<div class="grid gap-1.5">
		<label for="f-user" class="text-xs font-medium text-muted-foreground">User</label>
		<Input id="f-user" bind:value={user} class="w-32" />
	</div>
	<div class="grid gap-1.5">
		<label for="f-method" class="text-xs font-medium text-muted-foreground">Method</label>
		<NativeSelect id="f-method" class="w-28" bind:value={method}>
			<option value="">All</option>
			{#each ['POST', 'PUT', 'PATCH', 'DELETE'] as m}<option value={m}>{m}</option>{/each}
		</NativeSelect>
	</div>
	<div class="grid gap-1.5">
		<label for="f-status" class="text-xs font-medium text-muted-foreground">Status</label>
		<NativeSelect id="f-status" class="w-28" bind:value={status}>
			<option value="">All</option>
			{#each ['2xx', '3xx', '4xx', '5xx'] as s}<option value={s}>{s}</option>{/each}
		</NativeSelect>
	</div>
	<div class="grid gap-1.5">
		<label for="f-from" class="text-xs font-medium text-muted-foreground">From</label>
		<Input id="f-from" type="date" class="w-40" bind:value={from} />
	</div>
	<div class="grid gap-1.5">
		<label for="f-to" class="text-xs font-medium text-muted-foreground">To</label>
		<Input id="f-to" type="date" class="w-40" bind:value={to} />
	</div>
	<Button type="submit" variant="outline"><Filter />Apply filters</Button>
	{#if filtered}<Button variant="ghost" onclick={clear}><X />Clear filters</Button>{/if}
</form>

<PageRequest {...source} label="Loading audit log">
	{#snippet children(result)}
		{#if result.audit.length === 0}
			<EmptyState title={filtered ? 'No audit entries match' : 'No audit entries yet'}
				description={filtered ? 'No entries match these filters. Widen or clear them to see more.' : 'Sign-ins and changes made in the panel are recorded here.'} />
		{:else}
			{#snippet auditTimeCell(a: AuditEntry)}
				<span class="mr-2 text-muted-foreground md:hidden">Time (UTC)</span><time datetime={a.ts}>{stamp(a.ts)}</time>
			{/snippet}
			{#snippet auditActorCell(a: AuditEntry)}
				<span class="mr-2 text-muted-foreground md:hidden">Actor</span>{a.username || '—'}
				{#if a.token_id !== null}<Chip>token {a.token_id}</Chip>{/if}
			{/snippet}
			{#snippet auditActionCell(a: AuditEntry)}
				<span class="mr-2 text-muted-foreground md:hidden">Action</span>{a.action || '—'}
				{#if a.detail}<span class="block text-xs text-muted-foreground">{a.detail}</span>{/if}
			{/snippet}
			{#snippet auditReqCell(a: AuditEntry)}
				<span class="mr-2 text-muted-foreground md:hidden">Request</span><span class="font-medium">{a.method}</span> <code class="break-all">{a.path}</code>
			{/snippet}
			{#snippet auditStatusCell(a: AuditEntry)}
				<span class="mr-2 text-muted-foreground md:hidden">Status</span><span class="inline-flex items-center gap-1.5 text-xs tabular-nums"><span class="size-1.5 {auditStatusDot(a.status)}" aria-hidden="true"></span>{a.status}</span>
			{/snippet}
			{#snippet auditIpCell(a: AuditEntry)}
				<span class="mr-2 text-muted-foreground md:hidden">IP</span>{a.ip || '—'}
			{/snippet}
			{@const auditColumns: ColumnDef<AuditEntry, unknown>[] = [
				{ id: 'ts', header: 'Time (UTC)', meta: { cellClass: 'text-muted-foreground' }, cell: ({ row }) => renderSnippet(auditTimeCell, row.original) },
				{ id: 'actor', header: 'Actor', cell: ({ row }) => renderSnippet(auditActorCell, row.original) },
				{ id: 'action', header: 'Action', cell: ({ row }) => renderSnippet(auditActionCell, row.original) },
				{ id: 'request', header: 'Request', meta: { cellClass: 'text-xs' }, cell: ({ row }) => renderSnippet(auditReqCell, row.original) },
				{ id: 'status', header: 'Status', cell: ({ row }) => renderSnippet(auditStatusCell, row.original) },
				{ id: 'ip', header: 'IP', meta: { cellClass: 'text-xs text-muted-foreground' }, cell: ({ row }) => renderSnippet(auditIpCell, row.original) }
			]}
			<DataTable data={result.audit} columns={auditColumns} getRowId={(a) => String(a.id)} />
			{#if result.meta.total_pages > 1}
				<Pager meta={result.meta} noun="entry" plural="entries" {ongo} />
			{:else}
				<p class="pt-3 text-xs text-muted-foreground">{result.meta.total} {result.meta.total === 1 ? 'entry' : 'entries'}</p>
			{/if}
		{/if}
	{/snippet}
</PageRequest>
