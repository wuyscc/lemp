<script lang="ts">
	import type { Snippet } from 'svelte';
	import * as Card from '#lib/components/ui/card/index.js';
	let {
		title,
		count,
		href,
		linkLabel,
		children
	}: { title: string; count?: string | number; href?: string; linkLabel?: string; children: Snippet } =
		$props();
</script>

<Card.Root class="gap-0 rounded-none border py-0 shadow-none ring-0 transition-colors duration-150 hover:border-foreground/25">
	<Card.Header class="flex items-center justify-between border-b px-4 py-2 [.border-b]:pb-2">
		<Card.Title class="min-w-0 wrap-anywhere text-sm font-semibold">{title}</Card.Title>
		{#if href}
			<a href={href} class="text-[11px] tracking-[0.14em] text-primary uppercase hover:underline">{linkLabel} →</a>
		{:else if count !== undefined}
			<span class="text-[11px] text-muted-foreground">{count}</span>
		{/if}
	</Card.Header>
	<Card.Content class="p-4">{@render children()}</Card.Content>
</Card.Root>
