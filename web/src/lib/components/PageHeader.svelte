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

<div class="mb-6 flex items-end justify-between md:items-center gap-4">
	<div>
		<h1 class="text-2xl font-medium">{title}</h1>
		{#if subtitle}<p class="mt-1 text-xs text-muted-foreground">{subtitle}</p>{/if}
	</div>
	<div class="flex items-center gap-3">
		{@render children?.()}
		{#if href}
			<a href={href} class="text-[11px] tracking-[0.14em] text-primary uppercase hover:underline">{linkLabel} →</a>
		{/if}
	</div>
</div>
