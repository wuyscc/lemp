<script lang="ts">
	import { untrack } from 'svelte';
	import Pager from '#lib/components/Pager.svelte';
 import SegTabs from '#lib/components/SegTabs.svelte';
	import { goto, invalidate } from '$app/navigation';
	import { page } from '$app/state';
	import { Plus, RefreshCw, Search } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import RetryMessage from '#lib/components/RetryMessage.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import DatabasesTab from './DatabasesTab.svelte';
	import UsersTab from './UsersTab.svelte';

	import type { PageData } from './$types';

	let { data }: { data: PageData & NonNullable<Awaited<PageData['request']>['value']> } = $props();
	const params = $derived(page.url.searchParams);
	const sort = $derived(params.get('sort') ?? 'name');
	let q = $derived(page.url.searchParams.get('q') ?? '');
	let createDb = $state(false);
	let createUser = $state(false);
	const tabs = [
		['databases', 'Databases'],
		['users', 'Users']
	] as const;
	const noun = $derived(data.tab === 'users' ? 'user' : 'database');
	const rows = $derived(data.tab === 'users' ? data.users : data.databases);
	const openCreate = () => (data.tab === 'users' ? (createUser = true) : (createDb = true));

	function go(changes: Record<string, string | null>) {
		const u = new URL(page.url.href);
		for (const [k, v] of Object.entries(changes)) {
			if (v) u.searchParams.set(k, v);
			else u.searchParams.delete(k);
		}
		if (!('page' in changes)) u.searchParams.delete('page');
		goto(u);
	}
	const toggleSort = (f: string) => go({ sort: sort === f ? `-${f}` : f === 'name' && sort === `-${f}` ? null : f });
	function pick(t: string) {
		goto(t === 'users' ? '/databases?tab=users' : '/databases');
	}
	const refresh = () => invalidate('app:database-registry');
	$effect(() => {
		if (!data.info.engine || !params.has('add')) return;
		untrack(() => {
			const url = new URL(page.url.href);
			url.searchParams.delete('add');
			void goto(url, { shallow: true, replace: true, state: page.state });
			openCreate();
		});
	});
</script>

<svelte:head><title>Databases · meow</title></svelte:head>

<PageHeader title="Databases" subtitle="Databases and users on the local database server">
	{#if data.info.engine}
		<Button variant="outline" onclick={refresh}><RefreshCw />Refresh</Button>
		<Button onclick={openCreate} class="h-9 text-[11px] tracking-[0.14em] uppercase"><Plus />Add {noun}</Button>
	{/if}
</PageHeader>

{#if !data.info.engine}
	<div class="border bg-card p-8 text-center">
		<p class="text-sm">No database server is installed on this host.</p>
	</div>
{:else}
	{#if data.syncError}
		<RetryMessage message={'Could not sync with the database server. ' + data.syncError} retry={refresh} />
	{/if}
	<SegTabs tabs={tabs.map(([value, label]) => ({ value, label }))} label="Databases and users" bind:value={() => data.tab, pick}>
 <div>
		<form
			role="search"
			class="flex flex-wrap items-end gap-3 pb-4"
			onsubmit={(e) => {
				e.preventDefault();
				go({ q: q.trim() || null });
			}}
		>
			<div class="grid min-w-48 flex-1 gap-1.5 sm:max-w-sm">
				<label for="q" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Search {data.tab === 'users' ? 'users' : 'databases'}</label>
				<Input id="q" type="search" bind:value={q} autocomplete="off" />
			</div>
			<Button type="submit" variant="outline" class="h-9 text-[11px] tracking-[0.14em] uppercase"><Search />Search</Button>
		</form>

		{#if rows.length === 0}
			<div class="border bg-card p-8 text-center">
				{#if data.meta.total > 0 || params.get('q')}
					<p class="text-sm">{data.meta.total > 0 ? `No ${noun}s on this page.` : `No ${noun}s match.`}</p>
					{#if data.meta.total > 0}<Button variant="outline" class="mt-4" onclick={() => go({ page: null })}>First page</Button>{/if}
				{:else}
					<p class="text-sm">No {noun}s yet.</p>
					<Button onclick={openCreate} class="mt-4 h-9 text-[11px] tracking-[0.14em] uppercase"><Plus />Add {noun}</Button>
				{/if}
			</div>
		{/if}
		<!-- Always mounted: the dialogs live in the tab components, so they survive an empty list. -->
		{#key data.tab}
			{#if data.tab === 'users'}
				<UsersTab rows={data.users} options={data.options} info={data.info} live={data.live} {sort} ontoggle={toggleSort} bind:createOpen={createUser} />
			{:else}
				<DatabasesTab rows={data.databases} info={data.info} live={data.live} {sort} ontoggle={toggleSort} bind:createOpen={createDb} />
			{/if}
		{/key}
		{#if rows.length > 0}
			<Pager meta={data.meta} {noun} ongo={go} />
		{/if}
	</div>
 </SegTabs>
{/if}
