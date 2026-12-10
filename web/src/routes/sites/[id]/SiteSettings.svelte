<script lang="ts">
	import * as Alert from '#lib/components/ui/alert/index.js';
	import SegTabs from '#lib/components/SegTabs.svelte';
	import { localTabs } from '#lib/local-tabs.svelte.js';
	import PageRequest from '#lib/components/PageRequest.svelte';
	import NetworkTab from './NetworkTab.svelte';
	import { goto, invalidateAll } from '$app/navigation';
	import { ChevronLeft, TriangleAlert } from '@lucide/svelte';
	import StatusBadge from '#lib/components/StatusBadge.svelte';
	import DeleteSiteDialog from '#lib/components/DeleteSiteDialog.svelte';
	import GeneralTab from './GeneralTab.svelte';
	import PhpTab from './PhpTab.svelte';
	import AccessTab from './AccessTab.svelte';
	import SnippetsTab from './SnippetsTab.svelte';
	import FileBrowser from '#lib/components/FileBrowser.svelte';
	import type { Site } from '#lib/api/sites.js';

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
	<div class="flex flex-wrap items-center gap-3 text-xs">
		<StatusBadge status={data.site.status} />
		<span class="text-muted-foreground">{data.site.php_version ? 'PHP ' + data.site.php_version : 'Static site'}</span>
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

<div class="min-w-0 border bg-card p-3 sm:p-4 {tab === 'files' || tab === 'snippets' ? '' : 'max-w-5xl'}">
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
