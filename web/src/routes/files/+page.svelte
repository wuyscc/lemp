<script lang="ts">
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import PageHeader from '#lib/components/PageHeader.svelte';
	import Panel from '#lib/components/Panel.svelte';
	import FileBrowser from '#lib/components/FileBrowser.svelte';

	let { data } = $props();
	const sel = 'h-9 w-full border border-input bg-transparent px-2 text-sm';
	const id = $derived(Number(page.url.searchParams.get('site')) || data.sites[0]?.id || 0);
	const site = $derived(data.sites.find((s: { id: number }) => s.id === id));

	function pick(v: string) {
		const u = new URL(page.url.href);
		u.searchParams.set('site', v);
		goto(u);
	}
</script>

<svelte:head><title>Files · meow</title></svelte:head>

<PageHeader title="Files" subtitle="Browse and edit site files; access is limited to each site's folder" />

{#if data.sites.length === 0}
	<div class="border bg-card p-8 text-center text-sm">No sites yet. <a href="/sites" class="text-primary hover:underline">Create a site</a> first.</div>
{:else}
	<div class="grid max-w-sm gap-1.5 pb-4">
		<label for="fm-site" class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">Site</label>
		<NativeSelect id="fm-site" class={sel} value={String(id)} onchange={(e) => pick(e.currentTarget.value)}>
			{#each data.sites as s (s.id)}<option value={s.id}>{s.domain}</option>{/each}
		</NativeSelect>
	</div>
	{#if site}
		<Panel title="Files">
			{#key site.id}<FileBrowser siteId={site.id} domain={site.domain} />{/key}
		</Panel>
	{/if}
{/if}
