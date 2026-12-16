<script lang="ts">
	import { Flame } from '@lucide/svelte';
	import Chip from '#lib/components/Chip.svelte';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import type { Firewall } from '#lib/api/security.js';

	let { firewall }: { firewall: Firewall | null } = $props();

	const nft = $derived(firewall?.backends.find((b) => b.name === 'nftables') ?? null);
</script>

{#if !nft || !nft.installed}
	<EmptyState
		icon={Flame}
		title="nftables is not installed"
		description="Install nftables or run the hardening command from the server with sudo; it allows SSH, HTTP and HTTPS."
		hint="sudo meow security harden"
	/>
{:else}
	<Panel title="Active nftables ruleset">
		<div class="space-y-3">
			<div class="flex flex-wrap items-center gap-3 text-xs">
				<span class="flex items-center gap-2 font-medium">
					<span class="size-1.5 shrink-0 {nft.active ? 'bg-ok' : 'bg-muted-foreground'}" aria-hidden="true"></span>
					{nft.active ? 'Active' : 'Inactive'}
				</span>
				<span class="text-muted-foreground">{nft.rules} {nft.rules === 1 ? 'rule' : 'rules'}</span>
			</div>

			{#if nft.ports.length > 0}
				<div class="flex flex-wrap items-center gap-1.5 text-xs">
					<span class="text-muted-foreground">Allowed ports:</span>
					{#each nft.ports as pt (pt)}
						<Chip>{pt}</Chip>
					{/each}
				</div>
			{/if}

			{#if nft.ruleset?.trim()}
				<pre class="max-h-[540px] overflow-auto border bg-background p-3 font-mono text-xs leading-relaxed text-foreground">{nft.ruleset}</pre>
			{:else}
				<p class="text-xs text-muted-foreground">No active nftables tables or rules are loaded.</p>
			{/if}

			{#if nft.truncated}
				<p class="text-xs text-muted-foreground">Output was truncated because the ruleset exceeds the display limit.</p>
			{/if}

			<p class="text-xs text-muted-foreground">
				This view is read-only. Firewall rules are managed above or on the server with the <code>meow security</code> command.
			</p>
		</div>
	</Panel>
{/if}
