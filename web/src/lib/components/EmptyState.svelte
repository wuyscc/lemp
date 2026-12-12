<script lang="ts">
	import type { Component, Snippet } from 'svelte';

	let {
		icon: Icon,
		title,
		description,
		hint,
		level = 3,
		actions
	}: {
		icon?: Component<{ class?: string }>;
		title: string;
		description?: string;
		/** A CLI command or other literal text, shown monospace. */
		hint?: string;
		level?: 2 | 3 | 4;
		/** One primary action, optionally followed by one secondary link. */
		actions?: Snippet;
	} = $props();
</script>

<div role="status" class="flex flex-col items-center gap-3 border border-dashed bg-card px-4 py-10 text-center">
	{#if Icon}
		<Icon class="size-6 text-muted-foreground" />
	{/if}
	<div role="heading" aria-level={level} class="text-sm font-semibold">{title}</div>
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
