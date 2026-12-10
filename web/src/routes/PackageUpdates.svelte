<script lang="ts">
	import { onMount } from 'svelte';
	import { ChevronDown, RefreshCw } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as Table from '#lib/components/ui/table/index.js';
	import { checkPackages, getPackageStatus, type PackageStatus } from '#lib/api/system.js';
	import { requestError } from '#lib/errors.js';

	let status = $state<PackageStatus>();
	let checking = $state(false);
	let error = $state('');

	async function load(refresh = false) {
		if (checking) return;
		checking = true;
		error = '';
		try {
			status = await (refresh ? checkPackages() : getPackageStatus());
		} catch (e) {
			error = requestError(e);
		} finally {
			checking = false;
		}
	}
	onMount(() => { void load(); });
</script>

<details class="group mt-6 border bg-card">
	<summary class="flex cursor-pointer list-none flex-wrap items-center justify-between gap-2 px-4 py-3 text-sm focus-visible:outline-2 focus-visible:outline-ring">
		<span class="flex items-center gap-2 font-semibold"><ChevronDown class="size-4 text-muted-foreground group-open:rotate-180" aria-hidden="true" />LEMP package updates</span>
		<span class="text-xs text-muted-foreground" aria-live="polite">
			{#if checking}Checking…
			{:else if status?.checked_at}{status.updates.length} pending{status.stale || error ? ' · Stale' : ''}
			{:else if error || status?.error}Check failed
			{:else}Awaiting first check{/if}
		</span>
	</summary>
	<div class="grid gap-3 border-t p-4">
		<div class="flex flex-wrap items-center justify-between gap-2">
			{#if status?.checked_at}
				<p class="text-xs text-muted-foreground">Last successful check <time datetime={status.checked_at}>{new Date(status.checked_at).toLocaleString()}</time></p>
			{:else}
				<p class="text-xs text-muted-foreground">No successful check yet.</p>
			{/if}
			<Button size="sm" variant="outline" disabled={checking} onclick={() => load(true)}>
				<RefreshCw class={checking ? 'motion-safe:animate-spin' : undefined} />{checking ? 'Checking…' : 'Check now'}
			</Button>
		</div>
		{#if error || status?.error}<p role="status" class="text-sm text-destructive">{error || status?.error}</p>{/if}
		{#if status?.updates.length}
			<Table.Root>
				<Table.Header>
					<Table.Row><Table.Head>Package</Table.Head><Table.Head>Installed</Table.Head><Table.Head>Candidate</Table.Head></Table.Row>
				</Table.Header>
				<Table.Body>
					{#each status.updates as row (row.name)}
						<Table.Row>
							<Table.Cell class="wrap-anywhere whitespace-normal">{row.name}</Table.Cell>
							<Table.Cell class="wrap-anywhere whitespace-normal font-mono text-xs">{row.installed}</Table.Cell>
							<Table.Cell class="wrap-anywhere whitespace-normal font-mono text-xs">{row.candidate}</Table.Cell>
						</Table.Row>
					{/each}
				</Table.Body>
			</Table.Root>
		{:else if status?.checked_at}
			<p class="text-sm text-muted-foreground">No updates found at the last successful check.</p>
		{/if}
	</div>
</details>
