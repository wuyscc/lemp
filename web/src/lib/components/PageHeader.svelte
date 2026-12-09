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

<div class="mb-6 flex flex-col gap-3 items-start">
	<div class="min-w-0">
		<h1 class="text-2xl font-semibold tracking-tight sm:text-3xl">{title}</h1>
		{#if subtitle}<p class="mt-1 text-xs text-muted-foreground">{subtitle}</p>{/if}
	</div>
	<div class="flex flex-wrap items-center gap-2 sm:gap-3">
		{@render children?.()}
		{#if href}
			<a href={href} class="text-xs text-primary underline-offset-4 hover:underline">{linkLabel}</a>
		{/if}
	</div>
</div>
