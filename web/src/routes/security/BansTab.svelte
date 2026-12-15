<script lang="ts">
	import type { ColumnDef } from '@tanstack/table-core';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { ShieldBan, ShieldOff } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import ConfirmActionDialog from '#lib/components/ConfirmActionDialog.svelte';
	import { stamp } from '#lib/api/backups.js';
	import { unbanIp, type IpBan } from '#lib/api/security.js';
	import { btn } from '#lib/table-classes.js';

	let { bans }: { bans: IpBan[] } = $props();

	let toUnban = $state<IpBan | null>(null);
</script>

{#if bans.length === 0}
	<EmptyState icon={ShieldBan} title="No login bans"
		description="An address that fails to sign in 10 times in 15 minutes, under any username, is banned from signing in for an hour. Repeat bans double, up to 24 hours." />
{:else}
	{#snippet banIpCell(b: IpBan)}
		<code>{b.ip}</code>
	{/snippet}
	{#snippet banActionsCell(b: IpBan)}
		<Button variant="outline" size="sm" class={btn} aria-label="Unban {b.ip}" onclick={() => (toUnban = b)}><ShieldOff />Unban</Button>
	{/snippet}
	{@const banColumns: ColumnDef<IpBan, unknown>[] = [
		{ id: 'ip', header: 'IP address', meta: { cellClass: 'font-medium' }, cell: ({ row }) => renderSnippet(banIpCell, row.original) },
		{ id: 'until', header: 'Banned until', meta: { cellClass: 'text-xs' }, accessorFn: (row) => `${stamp(row.until)} UTC` },
		{ id: 'strikes', header: 'Strikes', meta: { cellClass: 'text-xs' }, accessorKey: 'strikes' },
		{ id: 'created_at', header: 'Since', meta: { cellClass: 'text-xs text-muted-foreground' }, accessorFn: (row) => `${stamp(row.created_at)} UTC` },
		{ id: 'actions', header: 'Actions', meta: { srOnlyHeader: true, cellClass: 'text-right max-md:px-0 max-md:py-1 max-md:text-left' }, cell: ({ row }) => renderSnippet(banActionsCell, row.original) }
	]}
	<DataTable data={bans} columns={banColumns} getRowId={(b) => b.ip} />
{/if}

<p class="pt-3 text-xs text-muted-foreground">
	Bans only block the panel's sign-in. An address with a signed-in session is never banned. Failed attempts per username still lock that username for 15 minutes after 5 tries.
</p>

<ConfirmActionDialog
	bind:target={toUnban}
	title="Unban address"
	label="Unban"
	destructive={false}
	action={(b) => unbanIp(b.ip)}
	successMessage={(b) => `Unbanned ${b.ip}`}
>
	<p class="text-sm">Let <strong>{toUnban?.ip}</strong> sign in again? Its strikes are forgotten too.</p>
</ConfirmActionDialog>
