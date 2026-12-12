<script lang="ts">
	import type { Component, Snippet } from 'svelte';

	let {
		icon: Icon,
		title,
		description,
		hint,
		level = 3,
		bare = false,
		actions
	}: {
		icon?: Component<{ class?: string }>;
		title: string;
		description?: string;
		/** A CLI command or other literal text, shown monospace. */
		hint?: string;
		level?: 2 | 3 | 4;
		/** Drop the border and background when the parent already draws a frame. */
		bare?: boolean;
		/** One primary action, optionally followed by one secondary link. */
		actions?: Snippet;
	} = $props();
</script>

<div class="flex flex-col items-center gap-3 px-4 py-10 text-center {bare ? '' : 'border border-dashed bg-card'}">
	{#if Icon}
		<Icon class="size-6 text-muted-foreground" />
	{/if}
	<svelte:element this={`h${level}`} class="text-sm font-semibold">{title}</svelte:element>
	{#if description}
		<p class="max-w-prose text-sm text-muted-foreground">{description}</p>
	{/if}
	{#if hint}
		<code class="max-w-full overflow-x-auto border bg-muted px-2 py-1 text-xs whitespace-nowrap">{hint}</code>
	{/if}
	{#if actions}
		<div class="mt-1 flex flex-wrap items-center justify-center gap-3 text-sm">{@render actions()}</div>
	{/if}
</div>
