<script lang="ts">
	import type { Snippet } from 'svelte';
	import * as Field from '#lib/components/ui/field/index.js';

	let {
		id,
		label,
		error,
		hint,
		children
	}: { id: string; label: string; error?: string | string[]; hint?: string; children: Snippet } = $props();
	const msg = $derived(Array.isArray(error) ? error[0] : error);
</script>

<Field.Field class="gap-1.5">
	<Field.Label for={id} class="text-[10px] tracking-[0.14em] text-muted-foreground uppercase">{label}</Field.Label>
	{@render children()}
	{#if hint}<Field.Description id="{id}-hint" class="text-xs">{hint}</Field.Description>{/if}
	{#if msg}<Field.Error id="{id}-err" class="text-xs">{msg}</Field.Error>{/if}
</Field.Field>
