<script lang="ts">
	import * as Table from '#lib/components/ui/table/index.js';
	import { Flame } from '@lucide/svelte';
	import Chip from '#lib/components/Chip.svelte';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import { backendStatus, sortBackends } from '#lib/security-summary.js';
	import type { Firewall } from '#lib/api/security.js';

	let { firewall }: { firewall: Firewall | null } = $props();

	const backends = $derived(firewall ? sortBackends(firewall.backends) : []);
	const anyInstalled = $derived(backends.some((b) => b.installed));
</script>

{#if !anyInstalled}
	<EmptyState icon={Flame} title="No firewall is installed"
		description="Neither ufw, firewalld nor nftables was found. Turn on a firewall from the server with sudo; it allows SSH, HTTP and HTTPS."
		hint="sudo meow security harden" />
{:else}
	<div class="overflow-x-auto border bg-card">
		<Table.Root>
			<Table.Header>
				<Table.Row>
					<Table.Head>Backend</Table.Head>
					<Table.Head>Status</Table.Head>
					<Table.Head>Services and ports</Table.Head>
				</Table.Row>
			</Table.Header>
			<Table.Body>
				{#each backends as b (b.name)}
					<Table.Row class={b.active ? 'bg-primary/5' : ''}>
						<Table.Cell class="font-medium">
							<span class="flex items-center gap-2">
								<span class="size-1.5 shrink-0 {b.active ? 'bg-ok' : 'bg-muted-foreground'}" aria-hidden="true"></span>
								{b.name}
							</span>
						</Table.Cell>
						<Table.Cell class="text-xs {b.active ? '' : 'text-muted-foreground'}">
							{backendStatus(b)}{b.name === 'nftables' && b.active ? ` · ${b.rules} rules` : ''}
						</Table.Cell>
						<Table.Cell>
							{#if b.ports.length > 0 || b.services.length > 0}
								<span class="flex flex-wrap gap-1">
									{#each b.services as s (s)}<Chip>{s}</Chip>{/each}
									{#each b.ports as pt (pt)}<Chip>{pt}</Chip>{/each}
									{#if b.truncated}<span class="text-xs text-muted-foreground">and more</span>{/if}
								</span>
							{:else}
								<span class="text-xs text-muted-foreground">None listed</span>
							{/if}
						</Table.Cell>
					</Table.Row>
				{/each}
			</Table.Body>
		</Table.Root>
	</div>
	{#if backends.every((b) => !b.active)}<p class="pt-3 text-xs text-muted-foreground">No active firewall was detected.</p>{/if}
	<p class="pt-3 text-xs text-muted-foreground">
		This view is read-only. Firewall rules are managed on the server with the <code>meow security</code> command.
	</p>
{/if}
