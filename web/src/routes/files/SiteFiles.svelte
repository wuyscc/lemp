<script lang="ts">
	import SitePicker from '#lib/components/SitePicker.svelte';

	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import FileBrowser from '#lib/components/FileBrowser.svelte';

	import type { PageData } from './$types';

	let { data }: { data: PageData & NonNullable<Awaited<PageData['request']>['value']> } = $props();
	function pick(v: string) {
		const url = new URL(page.url.href);
		url.searchParams.set('site', v);
		void goto(url, { reset: false });
	}
</script>

<svelte:head><title>Files · meow</title></svelte:head>

<PageHeader title="Files" subtitle="Browse and edit site files; access is limited to each site's folder" />

{#if data.sites.items.length === 0}
	<div class="border bg-card p-8 text-center text-sm">No sites yet. <a href="/sites" class="text-primary hover:underline">Create a site</a> first.</div>
{:else}
	<div class="grid max-w-sm gap-1.5 pb-4">
		<label for="fm-site" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Site</label>
		<SitePicker id="fm-site" initial={data.sites} value={data.site?.id ?? ''} selectedLabel={data.site?.domain} onpick={pick} />
	</div>
	{#if data.site}
		<Panel title="Files">
			{#key data.site.id}<FileBrowser siteId={data.site.id} domain={data.site.domain} />{/key}
		</Panel>
	{/if}
{/if}
