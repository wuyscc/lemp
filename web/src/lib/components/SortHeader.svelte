<script lang="ts">
	import { ArrowDown, ArrowUp } from '@lucide/svelte';

	let { field, label, sort, ontoggle }: { field: string; label: string; sort: string; ontoggle: (f: string) => void } = $props();
</script>

<th scope="col" aria-sort={sort === field ? 'ascending' : sort === `-${field}` ? 'descending' : 'none'} class="p-0">
	<button
		type="button"
		onclick={() => ontoggle(field)}
		class="flex w-full items-center gap-1 px-3 py-2 text-left text-[10px] font-medium tracking-[0.14em] text-muted-foreground uppercase hover:text-foreground"
	>
		{label}
		{#if sort === field}<ArrowUp class="size-3" />{:else if sort === `-${field}`}<ArrowDown class="size-3" />{/if}
	</button>
</th>
