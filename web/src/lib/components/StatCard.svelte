<script lang="ts">
	import type { Component } from 'svelte';
	import * as Card from '#lib/components/ui/card/index.js';
	import { Progress } from '#lib/components/ui/progress/index.js';
	import { Skeleton } from '#lib/components/ui/skeleton/index.js';
	let {
		label,
		icon: Icon,
		value,
		unit,
		caption,
		meter
	}: {
		label: string;
		icon: Component<{ class?: string }>;
		value?: string | number | null;
		unit?: string;
		caption?: string;
		meter?: number;
	} = $props();
</script>

<Card.Root class="gap-0 rounded-none p-4 shadow-none ring-0 transition-colors duration-150 hover:bg-accent/25">
	<div class="flex items-start justify-between">
		<h2 class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">{label}</h2>
		<span class="flex size-6 items-center justify-center border text-muted-foreground" aria-hidden="true">
			<Icon class="size-3.5" />
		</span>
	</div>
	{#if value === undefined}
		<Skeleton class="mt-3 h-8 w-20" />
	{:else}
		<p class="mt-3 text-3xl font-medium">{value ?? '—'}{#if unit}<span class="ml-1.5 text-xs text-muted-foreground">{unit}</span>{/if}</p>
	{/if}
	{#if caption}
		<p class="mt-1 text-xs text-muted-foreground">{caption}</p>
	{:else if value === undefined}
		<Skeleton class="mt-2 h-3 w-28" />
	{/if}
	{#if meter !== undefined}<Progress value={meter} aria-label={label} class="mt-3 h-1 rounded-none" />{/if}
</Card.Root>
