<script lang="ts">
	import { invalidateAll } from '$app/navigation';
	import { Play, RefreshCw, RotateCw, Square } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import HelperUnavailable from '#lib/components/HelperUnavailable.svelte';
	import Modal from '#lib/components/Modal.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Chip from '#lib/components/Chip.svelte';
	import ServiceBadge from '#lib/components/ServiceBadge.svelte';
	import { api } from '#lib/api/client.js';
	import { requestError } from '#lib/errors.js';
	import type { Service, ServiceAction } from '#lib/api/system.js';

	let { data } = $props();
	let busy = $state<string | null>(null); // "unit action"
	let error = $state('');
	let toStop = $state<Service | null>(null);
	let refreshing = $state(false);

	const btn = 'text-[11px] tracking-[0.14em] uppercase';
	const th = 'px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase';
	const td = 'px-3 py-2 max-md:block max-md:px-0 max-md:py-0.5';
	const KIND = { nginx: 'Web server', 'php-fpm': 'PHP-FPM', database: 'Database' } as const;

	async function run(s: Service, action: ServiceAction) {
		busy = `${s.unit} ${action}`;
		error = '';
		try {
			await api('POST', `services/${encodeURIComponent(s.unit)}/${action}`);
			toStop = null;
		} catch (e) {
			error = `${s.name}: ${requestError(e)}`;
		} finally {
			busy = null;
		}
		await invalidateAll();
	}
	async function refresh() {
		refreshing = true;
		try {
			await invalidateAll();
		} finally {
			refreshing = false;
		}
	}
	const isBusy = (s: Service) => busy?.startsWith(`${s.unit} `) ?? false;
</script>

<svelte:head><title>Services · meow</title></svelte:head>

<PageHeader title="Services" subtitle="nginx, PHP-FPM and the database server">
	<Button variant="outline" onclick={refresh} disabled={refreshing} class="h-9 {btn}"><RefreshCw />Refresh</Button>
</PageHeader>

{#if error}<p role="alert" class="mb-4 border border-destructive px-3 py-2 text-xs text-destructive">{error}</p>{/if}

{#if data.error}
	<HelperUnavailable />
{:else}
<div class="border bg-card">
	<table class="w-full text-sm max-md:block">
		<thead class="border-b max-md:sr-only">
			<tr>
				<th scope="col" class={th}>Service</th>
				<th scope="col" class={th}>Type</th>
				<th scope="col" class={th}>Status</th>
				<th scope="col" class={th}><span class="sr-only">Actions</span></th>
			</tr>
		</thead>
		<tbody class="max-md:block">
			{#each data.services as s (s.unit)}
				<tr class="border-b last:border-b-0 hover:bg-accent/50 max-md:block max-md:p-3">
					<td class="{td} font-medium">{s.name}<span class="ml-2 text-xs font-normal text-muted-foreground">{s.unit}</span></td>
					<td class={td}><Chip>{KIND[s.kind]}</Chip></td>
					<td class={td}><ServiceBadge status={s.status} /></td>
					<td class="px-3 py-2 text-right max-md:block max-md:px-0 max-md:py-1 max-md:text-left">
						<span class="inline-flex flex-wrap gap-1 max-md:mt-1">
							<Button variant="outline" size="sm" disabled={isBusy(s) || s.status === 'active'} onclick={() => run(s, 'start')} class={btn}><Play />Start</Button>
							<Button variant="outline" size="sm" disabled={isBusy(s)} onclick={() => run(s, 'restart')} class={btn}><RotateCw />Restart</Button>
							<Button variant="outline" size="sm" disabled={isBusy(s) || s.status !== 'active'} onclick={() => run(s, 'reload')} class={btn}><RefreshCw />Reload</Button>
							<Button variant="outline" size="sm" disabled={isBusy(s) || s.status !== 'active'} onclick={() => { error = ''; toStop = s; }} class={btn}><Square />Stop</Button>
						</span>
					</td>
				</tr>
			{/each}
		</tbody>
	</table>
</div>
{/if}

<Modal bind:open={() => toStop !== null, (v) => { if (!v) toStop = null; }} title="Stop service">
	<div class="grid gap-4">
		<p class="text-sm">
			Stop <strong>{toStop?.name}</strong> ({toStop?.unit})?
			{#if toStop?.kind === 'nginx'}All sites go offline, and this panel too if it is served through nginx.{:else if toStop?.kind === 'database'}Sites that use the database will fail until it is started again.{:else}Sites using this PHP version return errors until it is started again.{/if}
		</p>
		<div class="flex justify-end gap-2">
			<Button variant="outline" onclick={() => (toStop = null)} class={btn}>Cancel</Button>
			<Button disabled={busy !== null} onclick={() => toStop && run(toStop, 'stop')} class="bg-destructive text-background hover:bg-destructive/80 {btn}"><Square />{busy ? 'Stopping…' : 'Stop service'}</Button>
		</div>
	</div>
</Modal>
