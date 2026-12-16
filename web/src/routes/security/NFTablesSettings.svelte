<script lang="ts">
	import { ShieldCheck } from '@lucide/svelte';
	import { Badge } from '#lib/components/ui/badge/index.js';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Checkbox } from '#lib/components/ui/checkbox/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import Chip from '#lib/components/Chip.svelte';
	import Field from '#lib/components/Field.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import SecurityTrial from '#lib/components/SecurityTrial.svelte';
	import { requestError } from '#lib/errors.js';
	import { getNFT, stageNFT, type NFTStatus } from '#lib/api/host-security.js';

	let { initial, editable }: { initial: NFTStatus; editable: boolean } = $props();
	let current = $derived(initial);
	let additional = $derived((current.ports ?? []).join(', '));
	let reviewed = $state(false);
	let showRawRules = $state(false);
	let error = $state('');
	let busy = $state(false);
	const pending = $derived(current.pending);
	const sshPorts = $derived(current.ssh_ports ?? []);
	const allowed = $derived([...new Set([...sshPorts, 80, 443])].sort((a, b) => a - b));
	const activeExtraPorts = $derived(pending ? (pending.ports ?? []) : (current.ports ?? []));
	const effectivePorts = $derived([...new Set([...allowed, ...activeExtraPorts])].sort((a, b) => a - b));

	function portLabel(port: number): string {
		const tags: string[] = [];
		if (sshPorts.includes(port)) tags.push('SSH');
		if (port === 80) tags.push('HTTP');
		if (port === 443) tags.push('HTTPS');
		return tags.length > 0 ? `${port}/tcp (${tags.join(', ')})` : `${port}/tcp`;
	}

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
				<label for="nft-reviewed" class="flex items-center gap-2 text-sm">
					<Checkbox id="nft-reviewed" bind:checked={reviewed} disabled={busy} />
					I’ve reviewed the ports I need and can test from another connection
				</label>
				<Button type="submit" disabled={busy || !reviewed}><ShieldCheck />{busy ? 'Applying…' : 'Start firewall trial'}</Button>
			{/if}
		</form>
	{/if}
	{#if current.managed || pending || current.rules}
		<div class="mt-4 space-y-3 border-t pt-4">
			<div class="flex flex-wrap items-center justify-between gap-2">
				<div class="flex flex-wrap items-center gap-2">
					<h3 class="text-sm font-semibold">Applied Meow rules</h3>
					<Badge variant="outline">Default: drop</Badge>
					{#if pending}
						<Badge variant="secondary">Trial active</Badge>
					{/if}
				</div>
				{#if current.rules}
					<Button type="button" variant="outline" size="sm" onclick={() => (showRawRules = !showRawRules)}>
						{showRawRules ? 'Hide raw ruleset' : 'Show raw ruleset'}
					</Button>
				{/if}
			</div>
			<div class="space-y-2 text-xs">
				<div class="flex flex-wrap items-center gap-1.5">
					<span class="text-muted-foreground">Allowed inbound TCP:</span>
					{#each effectivePorts as port (port)}
						<Chip>{portLabel(port)}</Chip>
					{/each}
				</div>
				<p class="text-muted-foreground">
					Also permitted: loopback (<code class="font-mono">lo</code>), established &amp; related connections, ICMPv4/ICMPv6, and DHCP client traffic.
				</p>
			</div>
			{#if current.rules && showRawRules}
				<pre class="max-h-72 overflow-auto border bg-background p-3 font-mono text-xs leading-relaxed text-foreground">{current.rules}</pre>
			{/if}
		</div>
	{/if}
	{#if error}<p class="mt-3 text-sm text-destructive" role="alert">{error}</p>{/if}
</Panel>
