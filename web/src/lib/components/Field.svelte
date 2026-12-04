<script lang="ts">
	import type { Snippet } from 'svelte';
	import { Label } from '#lib/components/ui/label/index.js';

	let {
		id,
		label,
		error,
		hint,
		children
	}: { id: string; label: string; error?: string | string[]; hint?: string; children: Snippet } = $props();
	const msg = $derived(Array.isArray(error) ? error[0] : error);
</script>

<div class="grid gap-1.5">
	<Label for={id} class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">{label}</Label>
	{@render children()}
	{#if hint}<p id="{id}-hint" class="text-xs text-muted-foreground">{hint}</p>{/if}
	{#if msg}<p id="{id}-err" class="text-xs text-destructive">{msg}</p>{/if}
</div>
