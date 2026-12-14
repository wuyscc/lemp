<script lang="ts">
	import { listQuery } from '#lib/list-query.svelte.js';
	import { untrack } from 'svelte';
	import Pager from '#lib/components/Pager.svelte';
	import type { ColumnDef } from '@tanstack/table-core';
	import DataTable from '#lib/components/DataTable.svelte';
	import { renderSnippet } from '#lib/components/ui/data-table/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { goto, invalidateAll } from '$app/navigation';
	import { page } from '$app/state';
	import { LayoutGrid, List, MoreHorizontal, Plus, Power, Search, Trash2 } from '@lucide/svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import * as DropdownMenu from '#lib/components/ui/dropdown-menu/index.js';
	import { readPreference, writePreference } from '#lib/preferences.js';
	import * as ToggleGroup from '#lib/components/ui/toggle-group/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import StatusBadge from '#lib/components/StatusBadge.svelte';
	import DeleteSiteDialog from '#lib/components/DeleteSiteDialog.svelte';
	import CreateSiteDialog from './CreateSiteDialog.svelte';
	import { siteBody } from '#lib/schemas/sites.js';
	import { getSite, updateSite, type ImportableSite, type Site } from '#lib/api/sites.js';
	import { daysText, STATUS_LABEL, type Cert } from '#lib/api/certs.js';
	import { CERT_STATUS_DOT } from '#lib/status.js';
	import { requestError } from '#lib/errors.js';
	import { toast } from '#lib/toast.js';
	import { enableWWWMessage } from '#lib/www.js';
	import ImportSites from '#lib/components/ImportSites.svelte';
	import LoadingPlaceholder from '#lib/components/LoadingPlaceholder.svelte';
	import RetryMessage from '#lib/components/RetryMessage.svelte';
	import EmptyState from '#lib/components/EmptyState.svelte';
	import { sitesEmpty } from '#lib/sites-empty.js';

	import type { PageData } from './$types';

	let { data }: { data: PageData & NonNullable<Awaited<PageData['request']>['value']> } = $props();
	// svelte-ignore state_referenced_locally
	const siteRules = data.rules!.site;
	const params = $derived(page.url.searchParams);
	const list = listQuery('domain');
	let q = $derived(page.url.searchParams.get('q') ?? '');
	let php = $state<string[] | null>(null);
	let databaseAvailable = $state(false);
	let defaultACMEEmail = $state('');
	$effect(() => {
		let active = true;
		void data.databaseAvailable.then((available) => { if (active) databaseAvailable = available; });
		void data.acmeEmail.then((email) => {
			if (active) defaultACMEEmail = email;
		});
		return () => { active = false; };
	});
	let importable = $state<ImportableSite[] | undefined>();
	let importFailed = $state(false);
	let phpFailed = $state(false);
	let certificateResult = $state<{ key: string; certificates: Map<string, Cert> | null }>();
	const domainKey = $derived(data.sites.map((site) => site.domain).sort().join(','));
	const certificateStatus = $derived(certificateResult?.key === domainKey ? certificateResult.certificates : undefined);

	$effect(() => {
		const pending = data.php;
		let current = true;
		pending.then((value) => {
			if (!current) return;
			phpFailed = value === null;
			if (value !== null) php = value;
		});
		return () => { current = false; };
	});

	$effect(() => {
		const pending = data.importable;
		let current = true;
		pending.then((value) => {
			if (!current) return;
			importFailed = value === null;
			if (value !== null) importable = value;
		});
		return () => { current = false; };
	});

	$effect(() => {
		const pending = data.certificates;
		const key = domainKey;
		let current = true;
		pending.then((certificates) => {
			if (current) certificateResult = { key, certificates };
		});
		return () => { current = false; };
	});

	const viewKey = 'meow-sites-view';
	let view = $state<'cards' | 'table'>(readPreference(viewKey) === 'table' ? 'table' : 'cards');
	function setView(value: string) {
		if (value !== 'cards' && value !== 'table') return;
		view = value;
		writePreference(viewKey, value);
	}
	let createOpen = $state(false);
	let toDelete = $state<Site | null>(null);
	let toggling = $state<Record<number, boolean>>({});

	async function toggleStatus(s: Site) {
		if (toggling[s.id]) return;
		const next = s.status === 'active' ? 'disabled' : 'active';
		toggling[s.id] = true;
		try {
			const full = await getSite(s.id);
			const saved = await updateSite(s.id, siteBody(full, { status: next }));
			await invalidateAll();
			toast.success(`${s.domain} ${next === 'active' ? 'enabled' : 'disabled'}`);
			const wwwMessage = next === 'active' ? enableWWWMessage(saved) : '';
			if (wwwMessage) toast.info(wwwMessage);
		} catch (e) {
			toast.error(`${s.domain}: ${requestError(e)}`);
		} finally {
			delete toggling[s.id];
		}
	}

	const siteColumns: ColumnDef<Site, unknown>[] = [
		{
			id: 'domain',
			header: 'Domain',
			meta: { sortField: 'domain' },
			cell: ({ row }) => renderSnippet(siteDomainCell, row.original)
		},
		{
			id: 'php_version',
			header: 'PHP',
			meta: { sortField: 'php_version' },
			cell: ({ row }) => renderSnippet(sitePhpCell, row.original)
		},
		{
			id: 'status',
			header: 'Status',
			meta: { sortField: 'status' },
			cell: ({ row }) => renderSnippet(siteStatusCell, row.original)
		},
		{
			id: 'created_at',
			header: 'Created',
			meta: { sortField: 'created_at', cellClass: 'text-muted-foreground' },
			cell: ({ row }) => renderSnippet(siteCreatedCell, row.original)
		},
		{
			id: 'certificate',
			header: 'Certificate',
			cell: ({ row }) => renderSnippet(siteCertCell, row.original)
		},
		{
			id: 'actions',
			header: 'Actions',
			meta: { srOnlyHeader: true, cellClass: 'text-right max-md:px-0 max-md:py-1 max-md:text-left' },
			cell: ({ row }) => renderSnippet(siteActionsCell, row.original)
		}
	];

	function openCreate() {
		createOpen = true;
	}

	$effect(() => {
		if (!params.has('add')) return;
		untrack(() => {
			const url = new URL(page.url.href);
			url.searchParams.delete('add');
			void goto(url, { shallow: true, replace: true, state: page.state });
			openCreate();
		});
	});

	const empty = $derived(sitesEmpty(data.sites.length, data.meta.total, params.get('q'), params.get('status')));
</script>

<svelte:head><title>Sites · meow</title></svelte:head>

<PageHeader title="Sites" subtitle="Manage sites, PHP versions, and certificates.">
	{#if empty.kind !== 'empty'}<Button onclick={openCreate} class="text-xs"><Plus />Add site</Button>{/if}
</PageHeader>

{#if importable}<ImportSites candidates={importable} />{/if}
{#if importFailed}<RetryMessage message="Could not load importable sites." retry={() => invalidateAll()} />{/if}
{#if data.sites.length > 0 && certificateStatus === undefined}
	<LoadingPlaceholder label="Checking certificates" class="sr-only" />
{/if}
{#if data.sites.length > 0 && certificateStatus === null}
	<RetryMessage message="Certificate status unavailable" retry={() => invalidateAll()} />
{/if}

{#snippet certificate(domain: string)}
	{@const cert = certificateStatus?.get(domain.toLowerCase())}
	{#if cert}
		<span class="inline-flex items-center gap-1.5"><span class="size-1.5 {CERT_STATUS_DOT[cert.status]}" aria-hidden="true"></span>{STATUS_LABEL[cert.status]} · {daysText(cert)}</span>
	{:else if certificateStatus === undefined}
		<span class="text-muted-foreground">Checking</span>
	{:else}
		<span class="text-muted-foreground">{certificateStatus === null ? 'Certificate status unavailable' : 'No certificate'}</span>
	{/if}
{/snippet}

{#snippet siteActions(site: Site)}
	<DropdownMenu.Root>
		<DropdownMenu.Trigger aria-label="Actions for {site.domain}"
			class="inline-flex size-8 shrink-0 items-center justify-center border bg-card hover:bg-accent focus-visible:outline-2 focus-visible:outline-ring">
			<MoreHorizontal class="size-4" aria-hidden="true" />
		</DropdownMenu.Trigger>
		<DropdownMenu.Content align="end" class="w-auto min-w-44">
			<DropdownMenu.Item class="whitespace-nowrap" disabled={!!toggling[site.id]} onSelect={() => toggleStatus(site)}>
				<Power class="size-4" />{toggling[site.id] ? 'Saving…' : site.status === 'active' ? 'Disable site' : 'Enable site'}
			</DropdownMenu.Item>
			<DropdownMenu.Separator />
			<DropdownMenu.Item class="whitespace-nowrap" variant="destructive" onSelect={() => (toDelete = site)}>
				<Trash2 class="size-4" />Delete site
			</DropdownMenu.Item>
		</DropdownMenu.Content>
	</DropdownMenu.Root>
{/snippet}

<form
	role="search"
	class="mb-4 flex flex-wrap items-end gap-3 border bg-card p-3"
	onsubmit={(e) => {
		e.preventDefault();
		list.go({ q: q.trim() || null });
	}}
>
	<div class="grid min-w-0 basis-full gap-1.5 sm:min-w-48 sm:max-w-sm sm:flex-1">
		<label for="q" class="text-xs font-medium text-muted-foreground">Search domains</label>
		<div class="relative">
			<Search class="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" aria-hidden="true" />
			<Input id="q" type="search" bind:value={q} class="pl-8" placeholder="example.com" autocomplete="off" />
		</div>
	</div>
	<div class="grid gap-1.5">
		<label for="status" class="text-xs font-medium text-muted-foreground">Status</label>
		<NativeSelect id="status" class="w-28 sm:w-36" value={params.get('status') ?? ''} onchange={(e) => list.go({ status: e.currentTarget.value || null })}>
			<option value="">All</option>
			<option value="active">Active</option>
			<option value="disabled">Disabled</option>
		</NativeSelect>
	</div>
	<Button type="submit" variant="outline" class="text-xs"><Search />Search</Button>
	<ToggleGroup.Root type="single" aria-label="View mode" bind:value={() => view, setView} class="h-9 rounded-none border border-input sm:ml-auto">
		<ToggleGroup.Item value="cards" class="h-full gap-1.5 rounded-none px-3 text-xs text-muted-foreground data-[state=on]:bg-foreground data-[state=on]:text-background data-[state=on]:hover:bg-foreground data-[state=on]:hover:text-background"><LayoutGrid class="size-3.5" />Cards</ToggleGroup.Item>
		<ToggleGroup.Item value="table" class="h-full gap-1.5 rounded-none px-3 text-xs text-muted-foreground data-[state=on]:bg-foreground data-[state=on]:text-background data-[state=on]:hover:bg-foreground data-[state=on]:hover:text-background"><List class="size-3.5" />Table</ToggleGroup.Item>
	</ToggleGroup.Root>
</form>

{#snippet siteDomainCell(s: Site)}
	<a href="/sites/{s.id}" class="wrap-anywhere font-medium text-primary underline-offset-4 hover:underline">{s.domain}</a>
{/snippet}
{#snippet sitePhpCell(s: Site)}
	<span class="text-muted-foreground md:hidden">PHP </span>{s.php_version || 'none'}
{/snippet}
{#snippet siteStatusCell(s: Site)}
	<StatusBadge status={s.status} />
{/snippet}
{#snippet siteCreatedCell(s: Site)}
	<span class="md:hidden">Created </span><time datetime={s.created_at}>{s.created_at.slice(0, 10)}</time>
{/snippet}
{#snippet siteCertCell(s: Site)}
	{@render certificate(s.domain)}
{/snippet}
{#snippet siteActionsCell(s: Site)}
	{@render siteActions(s)}
{/snippet}

{#snippet emptyState(bare: boolean)}
	{#if empty.kind === 'page'}
		<EmptyState level={2} {bare} title="No sites on this page" description="This page is past the last site.">
			{#snippet actions()}<Button variant="outline" onclick={() => list.go({ page: null })}>Back to first page</Button>{/snippet}
		</EmptyState>
	{:else if empty.kind === 'filtered'}
		<EmptyState level={2} {bare} title="No sites match" description={empty.description}>
			{#snippet actions()}<Button variant="outline" onclick={() => { q = ''; list.go({ q: null, status: null }); }}>Clear filters</Button>{/snippet}
		</EmptyState>
	{:else}
		<EmptyState level={2} {bare} title="No sites yet" description="Add a site to serve it with nginx, PHP and HTTPS." hint="meow site add example.com">
			{#snippet actions()}<Button onclick={openCreate}><Plus />Add site</Button>{/snippet}
		</EmptyState>
	{/if}
{/snippet}

{#if data.sites.length === 0 && view === 'cards'}
	{@render emptyState(false)}
{:else if data.sites.length === 0}
	<div class="border bg-card">
		<DataTable data={[]} columns={siteColumns} bordered={false} sort={list.sort} onSort={list.toggleSort} />
		<div class="border-t">{@render emptyState(true)}</div>
	</div>
{:else}
	{#if view === 'cards'}
		<div class="grid grid-cols-[repeat(auto-fit,minmax(min(100%,17rem),22rem))] gap-3">
			{#each data.sites as s (s.id)}
				<article class="min-w-0 border bg-card">
					<div class="flex items-start justify-between gap-2 border-b px-3.5 py-3">
						<div class="min-w-0">
							<h2 class="text-sm font-semibold">
								<a href="/sites/{s.id}" class="wrap-anywhere text-primary underline-offset-4 hover:underline">{s.domain}</a>
							</h2>
							<div class="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1">
								<StatusBadge status={s.status} />
								{#if s.root && s.root !== '/'}
									<span class="wrap-anywhere text-xs text-muted-foreground" title="Document root">{s.root}</span>
								{/if}
							</div>
						</div>
						{@render siteActions(s)}
					</div>
					<dl class="grid gap-2 px-3.5 py-3 text-xs">
						<div class="flex items-center justify-between gap-2">
							<dt class="text-muted-foreground">PHP</dt>
							<dd>{s.php_version || 'Static'}</dd>
						</div>
						<div class="flex items-center justify-between gap-2">
							<dt class="text-muted-foreground">Certificate</dt>
							<dd class="text-right">{@render certificate(s.domain)}</dd>
						</div>
						<div class="flex items-center justify-between gap-2">
							<dt class="text-muted-foreground">Created</dt>
							<dd><time datetime={s.created_at}>{s.created_at.slice(0, 10)}</time></dd>
						</div>
					</dl>
				</article>
			{/each}
		</div>
	{:else}
		<DataTable data={data.sites} columns={siteColumns} getRowId={(s) => String(s.id)} sort={list.sort} onSort={list.toggleSort} />
	{/if}
	{#if data.meta.total_pages > 1}
		<Pager meta={data.meta} noun="site" ongo={list.go} />
	{:else}
		<p class="pt-3 text-xs text-muted-foreground">{data.meta.total} {data.meta.total === 1 ? 'site' : 'sites'}</p>
	{/if}
{/if}

<DeleteSiteDialog bind:site={toDelete} ondone={async () => {
	await invalidateAll();
	const current = Number(page.url.searchParams.get('page')) || 1;
	if (current > data.meta.page) list.go({ page: data.meta.page === 1 ? null : String(data.meta.page) });
}} />

<CreateSiteDialog
	bind:open={createOpen}
	{siteRules}
	{php}
	{phpFailed}
	{databaseAvailable}
	{defaultACMEEmail}
	onRetryPHP={() => invalidateAll()}
/>
