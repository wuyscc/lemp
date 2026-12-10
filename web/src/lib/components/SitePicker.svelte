<script lang="ts">
	import { onDestroy } from 'svelte';
	import { Button } from '#lib/components/ui/button/index.js';
	import { Input } from '#lib/components/ui/input/index.js';
	import { NativeSelect } from '#lib/components/ui/native-select/index.js';
	import { siteSelection, type SiteSelectionPage } from '#lib/site-selection.svelte.js';

	let {
		id, initial, value, onpick, byDomain = false,
		emptyLabel, selectedLabel, disabled = false, invalid = false, describedby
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
</script>

<div class="grid gap-1.5">
	{#if !disabled}
		<Input aria-label="Search sites" placeholder="Search domains" type="search" value={selection.query}
			oninput={(event) => selection.search(event.currentTarget.value)}
			onkeydown={(event) => { if (event.key === 'Enter') event.preventDefault(); }} />
	{/if}
	<NativeSelect {id} class="w-full" value={selection.current} {disabled} aria-invalid={invalid || undefined} aria-describedby={describedby}
		onchange={(event) => {
			const key = event.currentTarget.value;
			selection.pick(key);
			onpick(key);
		}}>
		{#if emptyLabel}<option value="">{emptyLabel}</option>{/if}
		{#if selection.current && !selection.options.some((option) => option.key === selection.current)}<option value={selection.current}>{selection.selectedLabel}</option>{/if}
		{#each selection.options as option (option.key)}
			<option value={option.key}>{option.label}</option>
		{/each}
	</NativeSelect>
	{#if !disabled && selection.hasMore}
		<Button type="button" variant="outline" size="sm" disabled={selection.busy} onclick={() => selection.more()}>More sites</Button>
	{/if}
	{#if selection.error}<p role="alert" class="text-xs text-destructive">{selection.error}</p>{/if}
	{#if selection.noMatches}<p class="text-xs text-muted-foreground">No matching sites.</p>{/if}
</div>
