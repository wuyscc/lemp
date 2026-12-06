<script lang="ts">
	import type { Snippet } from 'svelte';
	let {
		title,
		subtitle,
		href,
		linkLabel,
		children
	}: { title: string; subtitle?: string; href?: string; linkLabel?: string; children?: Snippet } =
		$props();
</script>

<div class="mb-6 flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between sm:gap-4">
	<div class="min-w-0">
		<h1 class="text-xl font-medium sm:text-2xl">{title}</h1>
		{#if subtitle}<p class="mt-1 text-xs text-muted-foreground">{subtitle}</p>{/if}
	</div>
	<div class="flex flex-wrap items-center gap-2 sm:gap-3">
		{@render children?.()}
		{#if href}
			<a href={href} class="text-[11px] tracking-[0.14em] text-primary uppercase transition-colors duration-150 hover:underline">{linkLabel} →</a>
		{/if}
	</div>
</div>
