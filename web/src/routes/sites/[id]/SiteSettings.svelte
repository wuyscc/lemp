<script lang="ts">
 import * as Alert from '#lib/components/ui/alert/index.js';
 import SegTabs from '#lib/components/SegTabs.svelte';
	import { page } from '$app/state';
 import LoadingPlaceholder from '#lib/components/LoadingPlaceholder.svelte';
 import NetworkTab from './NetworkTab.svelte';
 import { goto, invalidateAll } from '$app/navigation';
	import { ChevronLeft } from '@lucide/svelte';
	import PageHeader from '#lib/components/PageHeader.svelte';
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
	const tab = $derived(tabs.find(([value]) => value === page.url.searchParams.get('tab'))?.[0] ?? 'general');
	let status = $state('');
	let toDelete = $state<Site | null>(null);

	async function saved() {
		await invalidateAll();
		status = 'Saved';
	}
	function pick(t: typeof tab) {
		const url = new URL(page.url.href);
		if (t === 'general') url.searchParams.delete('tab');
		else url.searchParams.set('tab', t);
		status = '';
		void goto(url, { reset: false });
	}
</script>

<svelte:head><title>{data.site.domain} · meow</title></svelte:head>

<a href="/sites" class="mb-3 inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"><ChevronLeft class="size-3.5" />Sites</a>
<PageHeader title={data.site.domain} subtitle="PHP {data.site.php_version || 'none'}">
	<StatusBadge status={data.site.status} />
</PageHeader>

{#if data.site.imported}
	<Alert.Root role="status" variant="notice" class="mb-4">
		Imported from the installer. Its nginx config is unchanged. The first save here re-renders it in the panel's format and replaces any custom
		nginx directives, redirects or basic auth that config had; check the Redirects & access tab first.
	</Alert.Root>
{/if}

<div class="border bg-card p-4">
	<SegTabs tabs={tabs.map(([value, label]) => ({ value, label }))} label="Site settings" bind:value={() => tab, (v) => pick(v as typeof tab)}>
 <div>
		{#key [data.site.updated_at, data.site.ssl, data.site.http_port, data.site.https_port, tab].join('/')}
			{#if tab === 'general'}
				<GeneralTab site={data.site} rules={data.rules!.site} {saved} ondelete={() => (toDelete = data.site)} />
			{:else if tab === 'network'}
				<NetworkTab site={data.site} {saved} />
			{:else if tab === 'php'}
				{#await data.php}
					<LoadingPlaceholder label="Loading PHP settings" kind="form" />
				{:then php}
					{#if php}
						<PhpTab site={data.site} {php} rules={data.rules!.php} {saved} />
					{:else}
						<Alert.Root variant="destructive">Could not load PHP settings. <button type="button" class="underline" onclick={() => invalidateAll()}>Retry</button></Alert.Root>
					{/if}
				{/await}
			{:else if tab === 'snippets'}
				<SnippetsTab site={data.site} />
			{:else if tab === 'files'}
				<FileBrowser siteId={data.site.id} domain={data.site.domain} />
			{:else}
				<AccessTab site={data.site} rules={data.rules!.site} {saved} />
			{/if}
		{/key}
		<p role="status" class="text-xs text-ok not-empty:pt-3">{status}</p>
	</div>
 </SegTabs>
</div>

<DeleteSiteDialog bind:site={toDelete} ondone={() => goto('/sites', { invalidateAll: true })} />
