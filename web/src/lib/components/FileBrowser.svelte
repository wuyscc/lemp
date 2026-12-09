<script lang="ts">
	import * as Breadcrumb from '#lib/components/ui/breadcrumb/index.js';
	import { crumbs } from '#lib/api/files.js';
	import FileFolder from './FileFolder.svelte';

	let { siteId, domain }: { siteId: number; domain: string } = $props();
	let path = $state('');
	const sel = $derived(crumbs(path));
</script>

{#snippet crumb(name: string, to: string, current: boolean, cls: string)}
	<Breadcrumb.Item class="min-w-0">
		<Breadcrumb.Link class="text-left wrap-anywhere hover:text-primary {cls}">
			{#snippet child({ props })}
				<button type="button" class={props.class} data-slot="breadcrumb-link" aria-current={current ? 'page' : undefined} onclick={() => (path = to)}>{name}</button>
			{/snippet}
		</Breadcrumb.Link>
	</Breadcrumb.Item>
{/snippet}

<Breadcrumb.Root aria-label="Folder" class="pb-3">
	<Breadcrumb.List class="gap-1 sm:gap-1">
		{@render crumb(domain, '', sel.length === 0, sel.length === 0 ? 'font-medium text-foreground' : 'font-medium')}
		{#each sel as c, i (c.path)}
			<Breadcrumb.Separator />
			{@render crumb(c.name, c.path, i === sel.length - 1, i === sel.length - 1 ? 'font-medium text-foreground' : '')}
		{/each}
	</Breadcrumb.List>
</Breadcrumb.Root>

{#key [siteId, path].join(":")}
	<FileFolder {siteId} path={path} onopen={(folder) => (path = folder)} />
{/key}
