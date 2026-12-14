<script lang="ts">
	import EmptyState from '#lib/components/EmptyState.svelte';
	import { untrack } from 'svelte';
	import Pager from '#lib/components/Pager.svelte';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import { replaceState } from '$app/navigation';
	import { page } from '$app/state';
	import { Plus, RefreshCw, Search } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import RetryMessage from '#lib/components/RetryMessage.svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import PageRequest from '#lib/components/PageRequest.svelte';
	import { localTabs } from '#lib/local-tabs.svelte.js';
	import { pageRequest } from '#lib/page-request.js';
	import { requestState } from '#lib/request-state.svelte.js';
	import { tabRequest } from '#lib/tab-request.svelte.js';
	import DatabasesTab from './DatabasesTab.svelte';
	import UsersTab from './UsersTab.svelte';
	import RemoteAccessCard from './RemoteAccessCard.svelte';
	import { remoteAccounts } from '#lib/db-remote.js';
	import type { User } from '#lib/api/auth.js';
	import { loadDatabaseTab } from './load-tab.js';
	import type { LayoutData } from './$types';

	let { registry, user }: { registry: LayoutData['registry']; user?: User | null } = $props();
	const filterKeys = ['q', 'sort', 'page'];
	const tabs = localTabs(['databases', 'users'] as const, { databases: filterKeys, users: filterKeys });
	const params = $derived(tabs.params);
	const sort = $derived(params.get('sort') ?? 'name');
	let q = $derived(params.get('q') ?? '');
	let createDb = $state(false);
	let createUser = $state(false);
	const noun = $derived(tabs.tab === 'users' ? 'user' : 'database');
	const openCreate = () => (tabs.tab === 'users' ? (createUser = true) : (createDb = true));
	function pick(value: string) {
		tabs.select(value);
		q = tabs.params.get('q') ?? '';
	}
	const toggleSort = (f: string) => tabs.update({ sort: sort === f ? `-${f}` : f === 'name' && sort === `-${f}` ? null : f });
	const list = tabRequest(tabs, 'app:database-registry', () => registry,
		(tab, params, inventory) => loadDatabaseTab(inventory, tab, params));
	const inventory = requestState(() => ({
		request: pageRequest(registry.then(({ value, cause }) => {
			if (value === null) throw cause;
			return value;
		}))
	}));
	const engine = $derived(inventory.value?.info.engine);
	// With an engine, a null remote_access means the panel could not read it: the card says so.
	const remoteAccess = $derived(inventory.value?.info.remote_access ?? null);
	const accountsElsewhere = $derived(inventory.value?.live ? remoteAccounts(inventory.value.live.users) : null);
	const syncing = $derived(!inventory.result);
	$effect(() => {
		if (!engine || syncing || !page.url.searchParams.has('add')) return;
		untrack(() => {
			const url = new URL(page.url.href);
			url.searchParams.delete('add');
			replaceState(url, page.state);
			openCreate();
		});
	});
</script>

<svelte:head><title>Databases · meow</title></svelte:head>
<PageHeader title="Databases" subtitle="Databases and users on the local database server">
	{#if engine !== ''}
		<Button variant="outline" disabled={syncing} onclick={list.retry}><RefreshCw />{syncing ? 'Refreshing…' : 'Refresh'}</Button>
		<Button disabled={!engine || syncing} onclick={openCreate} class="text-xs"><Plus />Add {noun}</Button>
	{/if}
</PageHeader>

{#if engine === ''}
	<EmptyState level={2} title="No database server installed" description="Install MariaDB or MySQL on this host to create databases and users from the panel." hint="sudo apt install mariadb-server" />
{:else}
	{#if engine}<RemoteAccessCard access={remoteAccess} accounts={accountsElsewhere} {user} />{/if}
	<SegTabs manual tabs={[{ value: 'databases', label: 'Databases' }, { value: 'users', label: 'Users' }]} label="Databases and users" bind:value={() => tabs.tab, pick}>
		<form role="search" class="mb-4 flex flex-wrap items-end gap-3 border bg-card p-3"
			onsubmit={(e) => { e.preventDefault(); tabs.update({ q: q.trim() || null }); }}>
			<div class="grid min-w-0 basis-40 grow gap-1.5 sm:max-w-md">
				<label for="db-q" class="text-xs font-medium text-muted-foreground">Search {noun}s</label>
				<div class="relative">
					<Search class="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" aria-hidden="true" />
					<Input id="db-q" type="search" bind:value={q} class="pl-8" placeholder="Filter by name…" autocomplete="off" />
				</div>
			</div>
			<Button type="submit" variant="outline"><Search />Search</Button>
			{#if params.has('q')}
				<Button variant="ghost" onclick={() => { q = ''; tabs.update({ q: null }); }}>Clear search</Button>
			{/if}
		</form>

		<PageRequest {...list.source} label={'Loading ' + noun + 's'}>
			{#snippet children(result)}
				{@const rows = result.tab === 'users' ? result.users : result.databases}
				{#if result.syncError}
					<RetryMessage message={'Could not sync with the database server. ' + result.syncError} retry={list.retry} />
				{/if}
				{#if rows.length === 0}
					{#if result.meta.total > 0}
						<EmptyState level={2} title={`No ${noun}s on this page`} description="This page is past the last one.">
							{#snippet actions()}<Button variant="outline" onclick={() => tabs.update({ page: null })}>Back to first page</Button>{/snippet}
						</EmptyState>
					{:else if params.has('q')}
						<EmptyState level={2} title={`No ${noun}s match`} description="Nothing matches this search. Try a different term or clear the search.">
							{#snippet actions()}<Button variant="outline" onclick={() => { q = ''; tabs.update({ q: null }); }}>Clear search</Button>{/snippet}
						</EmptyState>
					{:else}
						<EmptyState level={2} title={`No ${noun}s yet`}
							description={noun === 'user' ? 'Add a database user to give an app access to its database.' : 'Add a database to store a site\'s data.'}>
							{#snippet actions()}<Button onclick={openCreate}><Plus />Add {noun}</Button>{/snippet}
						</EmptyState>
					{/if}
				{/if}
				{#if result.tab === 'users'}
					<UsersTab rows={result.users} options={result.options} info={result.info} live={result.live} {sort} ontoggle={toggleSort} bind:createOpen={createUser} />
				{:else}
					<DatabasesTab rows={result.databases} info={result.info} live={result.live} {sort} ontoggle={toggleSort} bind:createOpen={createDb} />
				{/if}
				{#if rows.length > 0}
					{#if result.meta.total_pages > 1}
						<Pager meta={result.meta} {noun} ongo={tabs.update} />
					{:else}
						<p class="pt-3 text-xs text-muted-foreground">{result.meta.total} {noun}{result.meta.total === 1 ? '' : 's'}</p>
					{/if}
				{/if}
			{/snippet}
		</PageRequest>
	</SegTabs>
{/if}
