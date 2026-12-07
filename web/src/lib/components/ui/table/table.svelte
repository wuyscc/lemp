<script lang="ts">
	import type { HTMLTableAttributes } from 'svelte/elements';
	import { cn } from '#lib/utils.js';

	let { class: className, children, ...props }: HTMLTableAttributes = $props();
</script>

<table {...props} data-slot="table" class={cn('w-full caption-bottom text-sm', className)}>
	{@render children?.()}
</table>
