<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import { localTabs } from '#lib/local-tabs.svelte.js';
	import PageRequest from '#lib/components/PageRequest.svelte';
	import NetworkTab from './NetworkTab.svelte';
	import { goto, invalidateAll } from '$app/navigation';
	import { ChevronLeft, ExternalLink, TriangleAlert } from '@lucide/svelte';
	import StatusBadge from '#lib/components/StatusBadge.svelte';
	import DeleteSiteDialog from '#lib/components/DeleteSiteDialog.svelte';
	import GeneralTab from './GeneralTab.svelte';
	import PhpTab from './PhpTab.svelte';
	import AccessTab from './AccessTab.svelte';
	import SnippetsTab from './SnippetsTab.svelte';
	import FileBrowser from '#lib/components/FileBrowser.svelte';
	import { siteURL, type Site } from '#lib/api/sites.js';

	import type { PageData } from './$types';

	let { data }: { data: PageData & NonNullable<Awaited<PageData['request']>['value']> } = $props();
	const tabs = [
		['general', 'General'],
		['network', 'Network & HTTPS'],
		['php', 'PHP'],
		['access', 'Redirects & access'],
		['snippets', 'Snippets'],
		['files', 'Files']
	] as const;
	const selection = localTabs(tabs.map(([value]) => value));
	const tab = $derived(selection.tab);
	let status = $state('');
	let toDelete = $state<Site | null>(null);

	async function saved() {
		await invalidateAll();
		status = 'Saved';
	}
</script>

<svelte:head><title>{data.site.domain} · meow</title></svelte:head>

<a href="/sites" class="mb-3 inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"><ChevronLeft class="size-3.5" />Sites</a>
<div class="mb-5 flex flex-wrap items-center gap-x-4 gap-y-2">
	<h1 class="min-w-0 wrap-anywhere text-2xl font-semibold tracking-tight sm:text-3xl">{data.site.domain}</h1>
	<div class="flex flex-wrap items-center gap-2 text-xs">
		<span class="inline-flex h-6 items-center border bg-muted px-2"><StatusBadge status={data.site.status} /></span>
		<span class="inline-flex h-6 items-center border px-2 font-medium {data.site.php_version ? 'border-primary/50 bg-primary/10 text-primary' : 'text-muted-foreground'}">{data.site.php_version ? 'PHP ' + data.site.php_version : 'Static site'}</span>
		<a href={siteURL(data.site)} target="_blank" rel="noopener noreferrer"
			class="inline-flex h-6 items-center gap-1 border px-2 text-muted-foreground hover:bg-accent hover:text-foreground">
			<ExternalLink class="size-3" aria-hidden="true" />Open site
		</a>
	</div>
</div>

{#if data.site.imported}
	<Alert.Root role="status" variant="notice" class="mb-4 max-w-4xl bg-card">
		<TriangleAlert class="size-4 text-primary" />
		<div>
			<p class="font-medium">Imported from the installer</p>
			<p class="mt-1 max-w-[76ch] text-muted-foreground">
				The first save replaces any custom Nginx directives, redirects, and basic auth in the imported configuration.
				<button type="button" onclick={() => selection.select('access')} class="text-primary underline underline-offset-4">Review Redirects &amp; access</button>
			</p>
		</div>
	</Alert.Root>
{/if}

<div class="min-w-0 border bg-card p-3 sm:p-4">
	<SegTabs manual tabs={tabs.map(([value, label]) => ({ value, label }))} label="Site settings" bind:value={() => tab, selection.select}>
		{#snippet panel(section)}
			{#if section === 'general'}
				<GeneralTab site={data.site} rules={data.rules!.site} {saved} ondelete={() => (toDelete = data.site)} />
			{:else if section === 'network'}
				<NetworkTab site={data.site} {saved} />
			{:else if section === 'php'}
				<PageRequest request={data.php} label="Loading PHP settings" kind="form">
					{#snippet children(php)}
						<PhpTab site={data.site} {php} rules={data.rules!.php} {saved} />
					{/snippet}
				</PageRequest>
			{:else if section === 'snippets' && tab === 'snippets'}
				<SnippetsTab site={data.site} />
			{:else if section === 'files' && tab === 'files'}
				<FileBrowser siteId={data.site.id} domain={data.site.domain} />
			{:else if section === 'access'}
				<AccessTab site={data.site} rules={data.rules!.site} {saved} />
			{/if}
		{/snippet}
	</SegTabs>
	<p role="status" class="text-xs text-ok not-empty:pt-3">{status}</p>
</div>

<DeleteSiteDialog bind:site={toDelete} ondone={() => goto('/sites', { invalidateAll: true })} />
