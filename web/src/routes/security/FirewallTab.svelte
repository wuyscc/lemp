<script lang="ts">
	import type { ColumnDef } from '@tanstack/table-core';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { Flame } from '@lucide/svelte';
	import Chip from '#lib/components/Chip.svelte';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import { backendStatus, sortBackends } from '#lib/security-summary.js';
	import type { Firewall } from '#lib/api/security.js';

	let { firewall }: { firewall: Firewall | null } = $props();

	const backends = $derived(firewall ? sortBackends(firewall.backends) : []);
	const anyInstalled = $derived(backends.some((b) => b.installed));
	type FirewallBackendRow = (typeof backends)[number];
</script>

{#if !anyInstalled}
	<EmptyState icon={Flame} title="No firewall is installed"
		description="Neither ufw, firewalld nor nftables was found. Turn on a firewall from the server with sudo; it allows SSH, HTTP and HTTPS."
		hint="sudo meow security harden" />
{:else}
	{#snippet fwBackendCell(b: FirewallBackendRow)}
		<span class="flex items-center gap-2">
			<span class="size-1.5 shrink-0 {b.active ? 'bg-ok' : 'bg-muted-foreground'}" aria-hidden="true"></span>
			{b.name}
		</span>
	{/snippet}
	{#snippet fwStatusCell(b: FirewallBackendRow)}
		<span class="text-xs {b.active ? '' : 'text-muted-foreground'}">
			{backendStatus(b)}{b.name === 'nftables' && b.active ? ` · ${b.rules} rules` : ''}
		</span>
	{/snippet}
	{#snippet fwPortsCell(b: FirewallBackendRow)}
		{#if b.ports.length > 0 || b.services.length > 0}
			<span class="flex flex-wrap gap-1">
				{#each b.services as s (s)}<Chip>{s}</Chip>{/each}
				{#each b.ports as pt (pt)}<Chip>{pt}</Chip>{/each}
				{#if b.truncated}<span class="text-xs text-muted-foreground">and more</span>{/if}
			</span>
		{:else}
			<span class="text-xs text-muted-foreground">None listed</span>
		{/if}
	{/snippet}
	{@const fwColumns: ColumnDef<FirewallBackendRow, unknown>[] = [
		{ id: 'backend', header: 'Backend', meta: { cellClass: 'font-medium' }, cell: ({ row }) => renderSnippet(fwBackendCell, row.original) },
		{ id: 'status', header: 'Status', cell: ({ row }) => renderSnippet(fwStatusCell, row.original) },
		{ id: 'ports', header: 'Services and ports', cell: ({ row }) => renderSnippet(fwPortsCell, row.original) }
	]}
	<DataTable
		data={backends}
		columns={fwColumns}
		responsive={false}
		getRowId={(b) => b.name}
		rowClass={(b) => (b.active ? 'bg-primary/5' : '')}
		class="overflow-x-auto"
	/>
	{#if backends.every((b) => !b.active)}<p class="pt-3 text-xs text-muted-foreground">No active firewall was detected.</p>{/if}
	<p class="pt-3 text-xs text-muted-foreground">
		This view is read-only. Firewall rules are managed on the server with the <code>meow security</code> command.
	</p>
{/if}
