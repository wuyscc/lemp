<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { invalidateAll } from '$app/navigation';
	import { ShieldBan } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import { requestError } from '#lib/errors.js';
	import { stamp } from '#lib/api/backups.js';
	import { toast } from '#lib/toast.js';
	import { unbanIp, type IpBan } from '#lib/api/security.js';

	let { bans }: { bans: IpBan[] } = $props();

	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const td = 'max-md:block max-md:px-0 max-md:py-0.5 max-md:wrap-anywhere';

	let toUnban = $state<IpBan | null>(null);
	let busy = $state(false);
	let actionError = $state('');

	async function unban() {
		if (!toUnban) return;
		busy = true;
		actionError = '';
		try {
			await unbanIp(toUnban.ip);
		} catch (e) {
			actionError = requestError(e);
			return;
		} finally {
			busy = false;
		}
		toast.success(`Unbanned ${toUnban.ip}`);
		toUnban = null;
		await invalidateAll();
	}
</script>

{#if bans.length === 0}
	<EmptyState icon={ShieldBan} title="No login bans"
		description="An address that fails to sign in 10 times in 15 minutes, under any username, is banned from signing in for an hour. Repeat bans double, up to 24 hours." />
{:else}
	<div class="border bg-card">
		<Table.Root class="max-md:block">
			<Table.Header class="max-md:sr-only">
				<Table.Row>
					<Table.Head>IP address</Table.Head>
					<Table.Head>Banned until</Table.Head>
					<Table.Head>Strikes</Table.Head>
					<Table.Head>Since</Table.Head>
					<Table.Head><span class="sr-only">Actions</span></Table.Head>
				</Table.Row>
			</Table.Header>
			<Table.Body class="max-md:block">
				{#each bans as b (b.ip)}
					<Table.Row class="max-md:block max-md:p-3">
						<Table.Cell class="{td} font-medium"><code>{b.ip}</code></Table.Cell>
						<Table.Cell class="{td} text-xs">{stamp(b.until)} UTC</Table.Cell>
						<Table.Cell class="{td} text-xs">{b.strikes}</Table.Cell>
						<Table.Cell class="{td} text-xs text-muted-foreground">{stamp(b.created_at)} UTC</Table.Cell>
						<Table.Cell class="text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
							<Button variant="outline" size="sm" class={btn} aria-label="Unban {b.ip}" onclick={() => { actionError = ''; toUnban = b; }}>Unban</Button>
						</Table.Cell>
					</Table.Row>
				{/each}
			</Table.Body>
		</Table.Root>
	</div>
{/if}

<p class="pt-3 text-xs text-muted-foreground">
	Bans only block the panel's sign-in. An address with a signed-in session is never banned. Failed attempts per username still lock that username for 15 minutes after 5 tries.
</p>

<Modal bind:open={() => toUnban !== null, (v) => { if (!v) toUnban = null; }} title="Unban address">
	<div class="grid gap-4">
		<p class="text-sm">Let <strong>{toUnban?.ip}</strong> sign in again? Its strikes are forgotten too.</p>
		{#if actionError}<Alert.Root variant="destructive">{actionError}</Alert.Root>{/if}
		<div class="flex justify-end gap-2">
			<Button variant="outline" class={btn} onclick={() => (toUnban = null)}>Cancel</Button>
			<Button class={btn} disabled={busy} onclick={unban}>Unban</Button>
		</div>
	</div>
</Modal>
