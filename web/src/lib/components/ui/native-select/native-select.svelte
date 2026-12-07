<script lang="ts" generics="Value">
	import type { HTMLSelectAttributes } from 'svelte/elements';
	import { cn } from '#lib/utils.js';

	let { value = $bindable(), class: className, children, ...props }: Omit<HTMLSelectAttributes, 'value'> & {
		value?: Value;
	} = $props();
</script>

<select {...props} bind:value data-slot="native-select"
	class={cn('border-input h-9 rounded-md border bg-transparent px-2 text-sm outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50', className)}>
	{@render children?.()}
</select>
