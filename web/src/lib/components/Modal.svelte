<script lang="ts">
	import type { Snippet } from 'svelte';
	import { X } from '@lucide/svelte';

	let { open = $bindable(false), title, wide = false, children }: { open: boolean; title: string; wide?: boolean; children: Snippet } = $props();
	const uid = $props.id();
	let el: HTMLDialogElement;

	$effect(() => {
		if (open && !el.open) el.showModal();
		else if (!open && el.open) el.close();
	});
</script>

<!-- Native dialog: focus trap, Escape and backdrop come from the browser. -->
<dialog
	bind:this={el}
	onclose={() => (open = false)}
	aria-labelledby="{uid}-title"
	class="m-auto w-[calc(100%-2rem)] {wide ? 'max-w-4xl' : 'max-w-xl'} border bg-card p-0 text-card-foreground backdrop:bg-background/70"
>
	<div class="flex items-center justify-between border-b px-4 py-3">
		<h2 id="{uid}-title" class="text-[11px] font-medium tracking-[0.14em] uppercase">{title}</h2>
		<button type="button" onclick={() => (open = false)} aria-label="Close" class="flex size-6 items-center justify-center text-muted-foreground hover:text-foreground">
			<X class="size-4" />
		</button>
	</div>
	{#if open}<div class="max-h-[75vh] overflow-y-auto p-4">{@render children()}</div>{/if}
</dialog>
