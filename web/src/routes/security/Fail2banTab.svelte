<script lang="ts">
	import type { ColumnDef } from '@tanstack/table-core';
	import * as Alert from '#lib/components/ui/alert/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { ChevronDown, ChevronRight, ShieldBan, ShieldOff } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import Field from '#lib/components/Field.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import { runAction } from '#lib/run-action.js';
	import { banFormError, sortJails } from '#lib/security-summary.js';
	import { changeFail2ban, type Fail2ban } from '#lib/api/security.js';

	let { fail2ban }: { fail2ban: Fail2ban | null } = $props();

	let actionError = $state('');
	let busy = $state(false);
	let expanded = $state<Record<string, boolean>>({});
	let banOpen = $state(false);
	let jail = $state('');
	let ip = $state('');
	let submitted = $state(false);
	let banError = $state('');

	const jails = $derived(fail2ban ? sortJails(fail2ban.jails) : []);
	type Fail2banJail = (typeof jails)[number];
	const problems = $derived(banFormError(jail, ip));

	function openBan(name = '') {
		jail = name;
		ip = '';
		submitted = false;
		banError = '';
		banOpen = true;
	}

	async function change(action: 'ban' | 'unban', name: string, address: string): Promise<boolean> {
		if (busy) return false;
		const r = await runAction(() => changeFail2ban(action, name, address.trim()), {
			busy: (b) => (busy = b),
			onError: (m) => {
				if (action === 'ban') banError = m;
				else actionError = m;
			}
		});
		return r.ok;
	}

	async function unban(name: string, address: string) {
		actionError = '';
		await change('unban', name, address);
	}

	async function ban(event: SubmitEvent) {
		event.preventDefault();
		submitted = true;
		banError = '';
		if (problems.jail || problems.ip) return;
		if (await change('ban', jail, ip)) banOpen = false;
	}
</script>

{#if fail2ban === null || !fail2ban.installed}
	<EmptyState icon={ShieldOff} title="fail2ban is not installed"
		description="fail2ban bans IPs that keep failing SSH or nginx logins. Turn it on from the server with sudo."
		hint="sudo meow security harden" />
{:else if !fail2ban.running}
	<EmptyState icon={ShieldOff} title="fail2ban is not running"
		description="fail2ban is installed but its service is stopped, so no jails are enforcing bans. Start it on the server, or run the hardening command to set it up again."
		hint="sudo meow security harden" />
{:else if jails.length === 0}
	<EmptyState icon={ShieldOff} title="No jails configured"
		description="fail2ban is running without any jails. The hardening command adds jails for SSH, nginx basic-auth and bot scans."
		hint="sudo meow security harden" />
{:else}
	{#if actionError}<Alert.Root variant="destructive" class="mb-4">{actionError}</Alert.Root>{/if}
	<div class="mb-3 flex items-center justify-between gap-3">
		<p class="text-xs text-muted-foreground">Expand a jail to see its banned IPs.</p>
		<Button onclick={() => openBan()} class="text-xs"><ShieldBan />Ban an IP</Button>
	</div>
	{#snippet jailNameCell(j: Fail2banJail)}
		{@const open = !!expanded[j.name]}
		<button type="button" class="flex items-center gap-1.5 focus-visible:outline-2 focus-visible:outline-ring"
			aria-expanded={open} aria-controls="jail-{j.name}-ips"
			onclick={() => (expanded[j.name] = !open)}>
			{#if open}<ChevronDown class="size-4" />{:else}<ChevronRight class="size-4" />{/if}
			{j.name}
		</button>
	{/snippet}
	{#snippet jailExpandedRow(j: Fail2banJail)}
		<Table.Row id="jail-{j.name}-ips" class="bg-muted/30">
			<Table.Cell colspan={4}>
				{#if j.banned_ips.length === 0}
					<p class="text-xs text-muted-foreground">No IPs are banned in this jail.</p>
				{:else}
					<ul class="grid gap-2">
						{#each j.banned_ips as address (address)}
							<li class="flex items-center justify-between gap-3 text-sm">
								<code class="min-w-0 wrap-anywhere">{address}</code>
								<Button type="button" size="sm" variant="outline" disabled={busy}
									aria-label="Unban {address} from {j.name}" onclick={() => unban(j.name, address)}>Unban</Button>
							</li>
						{/each}
					</ul>
					{#if j.ips_truncated}<p class="mt-2 text-xs text-muted-foreground">Only the first banned IPs are listed.</p>{/if}
				{/if}
			</Table.Cell>
		</Table.Row>
	{/snippet}
	{@const jailColumns: ColumnDef<Fail2banJail, unknown>[] = [
		{ id: 'jail', header: 'Jail', meta: { cellClass: 'font-medium' }, cell: ({ row }) => renderSnippet(jailNameCell, row.original) },
		{ id: 'currently_banned', header: 'Banned', meta: { headClass: 'text-right', cellClass: 'text-right tabular-nums' }, accessorKey: 'currently_banned' },
		{ id: 'total_banned', header: 'Total', meta: { headClass: 'text-right', cellClass: 'text-right text-muted-foreground tabular-nums' }, accessorKey: 'total_banned' },
		{ id: 'currently_failed', header: 'Failing', meta: { headClass: 'text-right', cellClass: 'text-right text-muted-foreground tabular-nums' }, accessorKey: 'currently_failed' }
	]}
	<DataTable
		data={jails}
		columns={jailColumns}
		responsive={false}
		getRowId={(j) => j.name}
		isExpanded={(j) => !!expanded[j.name]}
		expandedRow={jailExpandedRow}
		class="overflow-x-auto"
	/>
	{#if fail2ban.truncated}<p class="pt-3 text-xs text-muted-foreground">Only the first jails are shown.</p>{/if}

	<Modal bind:open={banOpen} title="Ban an IP" description="The address is blocked until it is unbanned or the jail's ban time ends." {busy}>
		<form id="ban-form" onsubmit={ban} class="grid gap-4" novalidate>
			{#if banError}<Alert.Root variant="destructive">{banError}</Alert.Root>{/if}
			<Field id="ban-jail" label="Jail" error={submitted ? problems.jail : ''}>
				<NativeSelect id="ban-jail" bind:value={jail} aria-invalid={submitted && !!problems.jail}>
					<option value="">Select a jail</option>
					{#each fail2ban.jails as j (j.name)}<option value={j.name}>{j.name}</option>{/each}
				</NativeSelect>
			</Field>
			<Field id="ban-ip" label="IP address" error={submitted ? problems.ip : ''}>
				<Input id="ban-ip" bind:value={ip} spellcheck="false" autocomplete="off" placeholder="203.0.113.7" aria-invalid={submitted && !!problems.ip} />
			</Field>
		</form>
		{#snippet footer()}
			<Button type="button" variant="outline" disabled={busy} onclick={() => (banOpen = false)}>Cancel</Button>
			<Button type="submit" form="ban-form" disabled={busy}><ShieldBan />Ban IP</Button>
		{/snippet}
	</Modal>
{/if}
