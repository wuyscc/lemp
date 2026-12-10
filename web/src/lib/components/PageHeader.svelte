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

<div class="mb-6 flex flex-col items-start gap-x-6 gap-y-3 lg:flex-row lg:items-start lg:justify-between">
	<div class="min-w-0">
		<h1 class="wrap-anywhere text-2xl font-semibold tracking-tight sm:text-3xl">{title}</h1>
		{#if subtitle}<p class="mt-1 max-w-[72ch] text-xs text-muted-foreground">{subtitle}</p>{/if}
	</div>
	{#if children || href}
		<div class="flex max-w-full flex-wrap items-center gap-2 lg:justify-end">
			{@render children?.()}
			{#if href}
				<a href={href} class="text-xs text-primary underline-offset-4 hover:underline">{linkLabel}</a>
			{/if}
		</div>
	{/if}
</div>
