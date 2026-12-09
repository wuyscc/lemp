<script lang="ts">
	import type { Component } from 'svelte';
	import * as Card from '#lib/components/ui/card/index.js';
	import { Progress } from '#lib/components/ui/progress/index.js';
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
		value: string | number | null;
		unit?: string;
		caption?: string;
		meter?: number;
	} = $props();
</script>

<Card.Root class="gap-0 rounded-none p-4 shadow-none ring-0 transition-colors duration-150 hover:bg-accent/25">
	<div class="flex items-start justify-between">
		<h2 class="text-xs text-muted-foreground">{label}</h2>
		<span class="flex size-6 items-center justify-center border text-muted-foreground" aria-hidden="true">
			<Icon class="size-3.5" />
		</span>
	</div>
	<p class="mt-3 font-medium {value === null ? 'text-sm text-muted-foreground' : 'text-3xl'}">{value ?? 'Unavailable'}{#if value !== null && unit}<span class="ml-1.5 text-xs text-muted-foreground">{unit}</span>{/if}</p>
	{#if caption}<p class="mt-1 text-xs text-muted-foreground">{caption}</p>{/if}
	{#if meter !== undefined}<Progress value={meter} aria-label={label} class="mt-3 h-1 rounded-none" />{/if}
</Card.Root>
