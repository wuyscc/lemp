<script lang="ts">
	import { onDestroy } from 'svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import Combobox, { type ComboboxItem } from '#lib/components/Combobox.svelte';
	import { siteSelection, type SiteSelectionPage } from '#lib/site-selection.svelte.js';

	let {
		id,
		initial,
		value,
		onpick,
		byDomain = false,
		emptyLabel,
		selectedLabel,
		disabled = false,
		invalid = false,
		describedby
	}: {
		id: string;
		initial: SiteSelectionPage;
		value: string | number;
		onpick: (value: string) => void;
		byDomain?: boolean;
		emptyLabel?: string;
		selectedLabel?: string;
		disabled?: boolean;
		invalid?: boolean;
		describedby?: string;
	} = $props();

	const selection = siteSelection(() => ({ initial, value, byDomain, selectedLabel }));
	$effect(() => { void selection.refreshInitial(); });
	$effect(() => { void selection.resolveSelected(); });
	onDestroy(selection.dispose);

	const displayLabel = $derived(
		selection.current
			? selection.selectedLabel
			: (emptyLabel ?? 'Select a site…')
	);

	const items = $derived<ComboboxItem[]>([
		...(emptyLabel ? [{ value: '', label: emptyLabel, filterValue: '__empty__' }] : []),
		...selection.options.map((option) => ({ value: option.key, label: option.label }))
	]);

	function choose(key: string) {
		selection.pick(key);
		onpick(key);
	}
</script>

<div class="grid gap-1">
	<Combobox
		{id}
		value={selection.current}
		{displayLabel}
		muted={!selection.current}
		placeholder="Search domains…"
		emptyText="No matching sites."
		showEmpty={selection.noMatches}
		{items}
		shouldFilter={false}
		query={selection.query}
		onQueryChange={(q) => selection.search(q)}
		onSelect={choose}
		{disabled}
		{invalid}
		{describedby}
	>
		{#snippet listFooter()}
			{#if selection.hasMore}
				<div class="border-t p-1.5">
					<Button type="button" variant="ghost" size="sm" class="w-full text-xs" disabled={selection.busy} onclick={() => selection.more()}>
						{selection.busy ? 'Loading…' : 'Load more sites'}
					</Button>
				</div>
			{/if}
		{/snippet}
	</Combobox>
	{#if selection.error}<p role="alert" class="text-xs text-destructive">{selection.error}</p>{/if}
</div>
