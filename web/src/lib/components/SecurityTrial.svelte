<script lang="ts">
	import { Check, RotateCcw } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { finishSecurityChange, type PendingSecurityChange } from '#lib/api/host-security.js';
	import { requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.js';

	let { change, editable, refresh }: {
		change: PendingSecurityChange;
		editable: boolean;
		refresh: () => Promise<void>;
	} = $props();
	let busy = $state(false);
	let error = $state('');
	let tested = $state(false);
	let now = $state(Date.now());
	const expired = $derived(Date.parse(change.deadline) <= now);

	$effect(() => {
		const id = setInterval(() => { now = Date.now(); }, 1000);
		return () => clearInterval(id);
	});

	$effect(() => {
		if (!expired) return;
		const id = setInterval(() => { void refresh().catch(() => {}); }, 4000);
		return () => clearInterval(id);
	});

	async function finish(decision: 'confirm' | 'cancel') {
		if (busy || !editable || (decision === 'confirm' && (!tested || expired))) return;
		busy = true;
		error = '';
		try {
			await finishSecurityChange(change.id, decision);
			toast.success(decision === 'confirm' ? 'Security change confirmed' : 'Security change cancelled');
			await refresh();
		} catch (err) {
			error = requestError(err);
			await refresh().catch(() => {});
		} finally {
			busy = false;
		}
	}
</script>

<div class="space-y-3 rounded border border-amber-500/40 bg-amber-500/5 p-3 text-sm" role="status">
	<p class="font-medium">{expired ? 'Confirmation window expired' : 'Change waiting for confirmation'}</p>
	{#if expired}
		<p class="text-muted-foreground">Meow is restoring the previous settings.</p>
	{:else}
		<p class="text-muted-foreground">
			{#if change.kind === 'ssh'}
				Keep this session open and verify a new SSH login{change.ports?.length ? ` on port ${change.ports.at(-1)}` : ''}.
			{:else}
				From a separate connection, verify SSH, the Meow panel and any public services you need.
			{/if}
			Meow restores the previous settings if you don’t confirm by {new Date(change.deadline).toLocaleTimeString()}.
		</p>
	{/if}
	{#if editable}
		{#if !expired}
			<label class="flex items-center gap-2">
				<input type="checkbox" bind:checked={tested} disabled={busy} />
				I verified access from a new connection
			</label>
		{/if}
		<div class="flex flex-wrap gap-2">
			<Button variant="outline" disabled={busy} onclick={() => finish('cancel')}><RotateCcw />Restore previous settings</Button>
			<Button disabled={busy || expired || !tested} onclick={() => finish('confirm')}><Check />Confirm change</Button>
		</div>
	{/if}
	{#if error}<p class="text-destructive">{error}</p>{/if}
</div>
