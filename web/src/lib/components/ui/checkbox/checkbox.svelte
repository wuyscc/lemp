<script lang="ts">
	import { Checkbox as Primitive } from 'bits-ui';
	import { Check } from '@lucide/svelte';
	import { cn } from '#lib/utils.js';

	let { checked = $bindable(false), class: className, ...props }: Primitive.RootProps = $props();
</script>

<Primitive.Root {...props} bind:checked data-slot="checkbox"
	class={cn('size-4 shrink-0 rounded-sm border border-input outline-none focus-visible:ring-2 focus-visible:ring-ring data-[state=checked]:bg-primary data-[state=checked]:text-primary-foreground disabled:opacity-50', className)}>
	{#if checked}<Check class="size-3" />{/if}
</Primitive.Root>
