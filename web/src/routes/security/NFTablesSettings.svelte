<script lang="ts">
	import { ShieldCheck } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Field from '#lib/components/Field.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import SecurityTrial from '#lib/components/SecurityTrial.svelte';
	import { requestError } from '#lib/errors.js';
	import { getNFT, stageNFT, type NFTStatus } from '#lib/api/host-security.js';

	let { initial, editable }: { initial: NFTStatus; editable: boolean } = $props();
	let current = $derived(initial);
	let additional = $derived((current.ports ?? []).join(', '));
	let reviewed = $state(false);
	let error = $state('');
	let busy = $state(false);
	const pending = $derived(current.pending);
	const allowed = $derived([...new Set([...(current.ssh_ports ?? []), 80, 443])].sort((a, b) => a - b));

	async function refresh() { current = await getNFT(); }

	async function prepare(event: SubmitEvent) {
		event.preventDefault();
		if (!editable || busy || pending || !reviewed || current.blocked || !current.installed) return;
		const fields = additional.split(/[,\s]+/).filter(Boolean);
		const ports = [...new Set(fields.map(Number))].sort((a, b) => a - b);
		if (fields.some((field) => !/^\d+$/.test(field)) || ports.length > 32 || ports.some((port) => port < 1 || port > 65535)) {
			error = 'Enter up to 32 TCP port numbers from 1 to 65535, separated by commas.';
			return;
		}
		busy = true;
		error = '';
		try {
			const staged = await stageNFT(ports);
			current = { ...current, pending: staged };
			reviewed = false;
			await refresh();
		} catch (err) {
			error = requestError(err);
			await refresh().catch(() => {});
		} finally {
			busy = false;
		}
	}
</script>

<Panel title="Native nftables">
	{#if !pending && current.last_change}
		<p class="mb-3 text-sm text-muted-foreground">
			{current.last_change.state === 'reverted' ? 'Previous settings restored' : 'Last change applied'}
			· {new Date(current.last_change.at).toLocaleString()}
		</p>
	{/if}
	{#if pending}
		{#key pending.id}<SecurityTrial change={pending} {editable} {refresh} />{/key}
	{:else if !current.installed}
		<p class="text-sm text-muted-foreground">The nftables package is unavailable. Install the distribution’s nftables package before trying a native policy.</p>
	{:else if current.blocked}
		<p class="text-sm text-muted-foreground">Another firewall or an unmanaged input policy is active. Meow cannot manage a native policy while it is present.</p>
	{:else}
		<form class="space-y-3" onsubmit={prepare}>
			<p class="text-sm">{current.managed ? 'Active Meow policy' : 'Native policy available'}</p>
			<p class="text-sm text-muted-foreground">
				The policy permits established connections, loopback and essential network traffic. Incoming TCP connections are allowed on
				{allowed.join(', ')} and any additional ports below. Other new inbound traffic is dropped.
			</p>
			<Field id="nft-extra-ports" label="Additional allowed TCP ports" hint="Enter comma-separated ports. Include any panel, custom web or application ports you need.">
				<Input id="nft-extra-ports" placeholder="8443, 9000" bind:value={additional} disabled={!editable || busy} class="max-w-lg" />
			</Field>
			{#if editable}
				<label class="flex items-center gap-2 text-sm"><input type="checkbox" bind:checked={reviewed} disabled={busy} /> I’ve reviewed the ports I need and can test from another connection</label>
				<Button type="submit" disabled={busy || !reviewed}><ShieldCheck />{busy ? 'Applying…' : 'Start firewall trial'}</Button>
			{/if}
		</form>
	{/if}
	{#if error}<p class="mt-3 text-sm text-destructive" role="alert">{error}</p>{/if}
</Panel>
