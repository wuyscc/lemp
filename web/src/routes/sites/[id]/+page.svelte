<script lang="ts">
 import * as Alert from '#lib/components/ui/alert/index.js';
 import SegTabs from '#lib/components/SegTabs.svelte';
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

	let { data } = $props();
	const tabs = [
		['general', 'General'],
		['php', 'PHP'],
		['access', 'Redirects & access'],
		['snippets', 'Snippets'],
		['files', 'Files']
	] as const;
	let tab = $state<(typeof tabs)[number][0]>('general');
	let status = $state('');
	let toDelete = $state<Site | null>(null);

	async function saved() {
		await invalidateAll();
		status = 'Saved';
	}
	function pick(t: typeof tab) {
		tab = t;
		status = '';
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
		{#key data.site.updated_at + tab}
			{#if tab === 'general'}
				<GeneralTab site={data.site} rules={data.rules!.site} {saved} ondelete={() => (toDelete = data.site)} />
			{:else if tab === 'php'}
				<PhpTab site={data.site} php={data.php} rules={data.rules!.php} {saved} />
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
