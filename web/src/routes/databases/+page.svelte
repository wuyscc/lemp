<script lang="ts">
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { Plus, Search } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import DatabasesTab from './DatabasesTab.svelte';
	import UsersTab from './UsersTab.svelte';

	let { data } = $props();
	const params = $derived(page.url.searchParams);
	const sort = $derived(params.get('sort') ?? 'name');
	let q = $state(page.url.searchParams.get('q') ?? '');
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
		q = '';
		goto(t === 'users' ? '/databases?tab=users' : '/databases');
	}
	function onkeydown(e: KeyboardEvent) {
		const i = tabs.findIndex(([t]) => t === data.tab);
		const n = e.key === 'ArrowRight' ? i + 1 : e.key === 'ArrowLeft' ? i - 1 : null;
		if (n === null) return;
		const t = tabs[(n + tabs.length) % tabs.length][0];
		pick(t);
		document.getElementById(`tab-${t}`)?.focus();
	}
</script>

<svelte:head><title>Databases · meow-lemp</title></svelte:head>

<PageHeader title="Databases" subtitle="Databases and users on the local database server">
	{#if data.info.engine}
		<Button onclick={openCreate} class="h-9 text-[11px] tracking-[0.14em] uppercase"><Plus />Add {noun}</Button>
	{/if}
</PageHeader>

{#if !data.info.engine}
	<div class="border bg-card p-8 text-center">
		<p class="text-sm">No database server is installed on this host.</p>
	</div>
{:else}
	<div role="tablist" aria-label="Databases and users" class="mb-4 flex overflow-x-auto border">
		{#each tabs as [t, label]}
			<button
				role="tab"
				id="tab-{t}"
				aria-selected={data.tab === t}
				aria-controls="panel-databases"
				tabindex={data.tab === t ? 0 : -1}
				{onkeydown}
				onclick={() => pick(t)}
				class="px-4 py-2.5 text-[11px] font-medium tracking-[0.14em] whitespace-nowrap uppercase aria-selected:bg-primary aria-selected:text-primary-foreground not-aria-selected:text-muted-foreground not-aria-selected:hover:bg-accent not-aria-selected:hover:text-foreground"
			>
				{label}
			</button>
		{/each}
	</div>

	<div role="tabpanel" id="panel-databases" aria-labelledby="tab-{data.tab}">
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
			<nav aria-label="Pagination" class="flex items-center justify-between gap-3 pt-3 text-xs text-muted-foreground">
				<span>{data.meta.total} {data.meta.total === 1 ? noun : `${noun}s`} · page {data.meta.page} of {Math.max(data.meta.total_pages, 1)}</span>
				<span class="flex gap-2">
					<Button variant="outline" size="sm" disabled={data.meta.page <= 1} onclick={() => go({ page: String(data.meta.page - 1) })}>Previous</Button>
					<Button variant="outline" size="sm" disabled={data.meta.page >= data.meta.total_pages} onclick={() => go({ page: String(data.meta.page + 1) })}>Next</Button>
				</span>
			</nav>
		{/if}
	</div>
{/if}
