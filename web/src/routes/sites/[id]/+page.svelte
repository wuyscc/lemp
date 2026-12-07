<script lang="ts">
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
	function onkeydown(e: KeyboardEvent) {
		const i = tabs.findIndex(([t]) => t === tab);
		const n = e.key === 'ArrowRight' ? i + 1 : e.key === 'ArrowLeft' ? i - 1 : null;
		if (n === null) return;
		pick(tabs[(n + tabs.length) % tabs.length][0]);
		document.getElementById(`tab-${tab}`)?.focus();
	}
</script>

<svelte:head><title>{data.site.domain} · meow</title></svelte:head>

<a href="/sites" class="mb-3 inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"><ChevronLeft class="size-3.5" />Sites</a>
<PageHeader title={data.site.domain} subtitle="PHP {data.site.php_version || 'none'}">
	<StatusBadge status={data.site.status} />
</PageHeader>

{#if data.site.imported}
	<p role="status" class="mb-4 border border-primary px-3 py-2 text-xs">
		Imported from the installer. Its nginx config is unchanged. The first save here re-renders it in the panel's format and replaces any custom
		nginx directives, redirects or basic auth that config had; check the Redirects & access tab first.
	</p>
{/if}

<div class="border bg-card">
	<div role="tablist" aria-label="Site settings" class="flex overflow-x-auto border-b">
		{#each tabs as [t, label]}
			<button
				role="tab"
				id="tab-{t}"
				aria-selected={tab === t}
				aria-controls="panel-{t}"
				tabindex={tab === t ? 0 : -1}
				{onkeydown}
				onclick={() => pick(t)}
				class="px-4 py-2.5 text-[11px] font-medium tracking-[0.14em] whitespace-nowrap uppercase aria-selected:bg-primary aria-selected:text-primary-foreground not-aria-selected:text-muted-foreground not-aria-selected:hover:bg-accent not-aria-selected:hover:text-foreground"
			>
				{label}
			</button>
		{/each}
	</div>
	<div role="tabpanel" id="panel-{tab}" aria-labelledby="tab-{tab}" class="p-4">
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
		<p role="status" class="pt-3 text-xs text-ok">{status}</p>
	</div>
</div>

<DeleteSiteDialog bind:site={toDelete} ondone={() => goto('/sites', { invalidateAll: true })} />
